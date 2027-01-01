package scanner

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha512"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/Cloud-Foundations/Dominator/lib/filesystem"
	"github.com/Cloud-Foundations/Dominator/lib/format"
	"github.com/Cloud-Foundations/Dominator/lib/fsutil"
	"github.com/Cloud-Foundations/Dominator/lib/image"
	"github.com/Cloud-Foundations/Dominator/lib/log"
	"github.com/Cloud-Foundations/Dominator/lib/srpc"
	"github.com/Cloud-Foundations/Dominator/lib/stringutil"
	"github.com/Cloud-Foundations/Dominator/lib/tags/tagmatcher"
	proto "github.com/Cloud-Foundations/Dominator/proto/imageserver"
)

var (
	errNoAccess   = errors.New("no access to image")
	errNoAuthInfo = errors.New("no authentication information")
)

// validateName will validate if an image or directory name is valid.
func validateName(name string) error {
	leafName := path.Base(name)
	if leafName[0] == '.' {
		return errors.New("leaf name cannot start with '.'")
	}
	if name[0] == '/' {
		return errors.New("name cannot start with '/'")
	}
	if strings.HasPrefix(name, "..") {
		return errors.New(`name cannot start with ".."`)
	}
	if leafName[len(leafName)-1] == '~' {
		return errors.New("name cannot end with '~'")
	}
	if strings.ContainsRune(name, '\n') {
		return errors.New("name cannot contain newline")
	}
	return nil
}

// writeImage will write an image to the specified filename, ensuring that a
// failure during the process will not leave a corrupted/truncated file.
// The file checksum is returned.
// If exclusive is true, an error will be returned if the file already exists.
func writeImage(filename string, img *image.Image, exclusive bool) (
	[]byte, error) {
	tmpFilename := filename + "~"
	os.Remove(tmpFilename)
	file, err := os.OpenFile(tmpFilename, os.O_CREATE|os.O_RDWR|os.O_EXCL,
		fsutil.PublicFilePerms)
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmpFilename)
	defer file.Close()
	w := bufio.NewWriter(file)
	writer := fsutil.NewChecksumWriter(w)
	encoder := gob.NewEncoder(writer)
	if err := encoder.Encode(img); err != nil {
		return nil, err
	}
	if err := writer.WriteChecksum(); err != nil {
		return nil, err
	}
	fileChecksum := writer.GetChecksum()
	if err := w.Flush(); err != nil {
		return nil, err
	}
	if err := fsutil.FsyncFile(file); err != nil {
		return nil, err
	}
	if err := file.Close(); err != nil {
		return nil, err
	}
	if exclusive {
		if err := os.Link(tmpFilename, filename); err != nil {
			return nil, err
		}
	}
	if err := os.Rename(tmpFilename, filename); err != nil {
		return nil, err
	}
	return fileChecksum, nil
}

func (imdb *ImageDataBase) addImage(img *image.Image, name string,
	authInfo *srpc.AuthInformation) error {
	if path.Clean(name) != name {
		return errors.New("name is not clean")
	}
	if err := imdb.CheckAddAllowed(img, name, authInfo); err != nil {
		return err
	}
	if err := img.Verify(); err != nil {
		return err
	}
	if imageIsExpired(img) {
		imdb.Logger.Printf("Ignoring already expired image: %s\n", name)
		return nil
	}
	if err := imdb.prepareToWrite(name); err != nil {
		return err
	}
	doCleanup := true
	defer func() {
		if doCleanup {
			imdb.Lock()
			delete(imdb.imageMap, name)
			imdb.Unlock()
		}
	}()
	exclusive := imdb.ReplicationMaster == ""
	if err := imdb.writeImage(name, img, exclusive); err != nil {
		if os.IsExist(err) {
			return errors.New("cannot add previously deleted image: " + name)
		}
		return err
	}
	doCleanup = false
	return nil
}

// changeImageExpiration returns true if the image was changed, else false.
func (imdb *ImageDataBase) changeImageExpiration(name string,
	expiresAt time.Time, authInfo *srpc.AuthInformation) (bool, error) {
	if err := imdb.checkExpiration(expiresAt, authInfo); err != nil {
		return false, err
	}
	imdb.Lock()
	haveLock := true
	defer func() {
		if haveLock {
			imdb.Unlock()
		}
	}()
	img, err := imdb.getImageForWriteWithLock(name, authInfo)
	if err != nil {
		return false, err
	} else if img.image.ExpiresAt.IsZero() {
		return false, fmt.Errorf("image: %s does not expire", name)
	} else if !expiresAt.IsZero() && expiresAt.Before(img.image.ExpiresAt) {
		return false, errors.New("cannot shorten expiration time")
	} else if !expiresAt.IsZero() && expiresAt.Equal(img.image.ExpiresAt) {
		return false, nil // Nothing to do here. Move along now.
	}
	img.modifying = true
	defer func() {
		if !haveLock {
			imdb.Lock()
		}
		img.modifying = false
		if !haveLock {
			imdb.Unlock()
		}
	}()
	imdb.Unlock()
	haveLock = false
	fileChecksum, err := imdb.writeNewExpiration(name, img.image, expiresAt)
	if err != nil {
		return false, err
	}
	imdb.Lock()
	haveLock = true
	img.image.ExpiresAt = expiresAt
	img.fileChecksum = fileChecksum
	imdb.addNotifiers.sendPlain(name, "add", imdb.Logger)
	return true, nil
}

func (imdb *ImageDataBase) checkAddAllowed(img *image.Image, name string,
	authInfo *srpc.AuthInformation) error {
	if img == nil {
		return errors.New("nil image")
	}
	if path.Clean(name) != name {
		return errors.New("name is not clean")
	}
	if err := validateName(name); err != nil {
		return err
	}
	if err := imdb.checkExpiration(img.ExpiresAt, authInfo); err != nil {
		return err
	}
	imdb.RLock()
	if err := imdb.checkPermissions(name, nil, authInfo); err != nil {
		imdb.RUnlock()
		return err
	}
	imdb.RUnlock()
	return nil
}

// This must be called with the lock held.
func (imdb *ImageDataBase) checkChown(dirname, ownerGroup string,
	authInfo *srpc.AuthInformation) error {
	if authInfo == nil {
		return errNoAuthInfo
	}
	if authInfo.HaveMethodAccess {
		return nil
	}
	// If owner of parent, any group can be set.
	parentDirname := filepath.Dir(dirname)
	if directoryMetadata, ok := imdb.directoryMap[parentDirname]; ok {
		if directoryMetadata.OwnerGroup != "" {
			if _, ok := authInfo.GroupList[directoryMetadata.OwnerGroup]; ok {
				return nil
			}
		}
	}
	if _, ok := authInfo.GroupList[ownerGroup]; !ok {
		return fmt.Errorf("no membership of %s group", ownerGroup)
	}
	if directoryMetadata, ok := imdb.directoryMap[dirname]; !ok {
		return fmt.Errorf("no metadata for: \"%s\"", dirname)
	} else if directoryMetadata.OwnerGroup != "" {
		if _, ok := authInfo.GroupList[directoryMetadata.OwnerGroup]; ok {
			return nil
		}
	}
	return errNoAccess
}

func (imdb *ImageDataBase) checkDirectory(name string) bool {
	imdb.RLock()
	defer imdb.RUnlock()
	_, ok := imdb.directoryMap[name]
	return ok
}

func (imdb *ImageDataBase) checkExpiration(expiresAt time.Time,
	authInfo *srpc.AuthInformation) error {
	if expiresAt.IsZero() {
		if authInfo.HaveMethodAccess ||
			authInfo.Username == "" { // Internal call.
			return nil
		}
		return errors.New("not permitted to make image non-expiring")
	}
	expiresIn := time.Until(expiresAt)
	if authInfo != nil && authInfo.HaveMethodAccess {
		if authInfo.Username == "" {
			return nil // Internal call.
		}
		if expiresIn > imdb.MaximumExpirationDurationPrivileged {
			return fmt.Errorf("maximum expiration time is %s for you",
				format.Duration(imdb.MaximumExpirationDurationPrivileged))
		}
		return nil
	}
	if expiresIn > imdb.MaximumExpirationDuration {
		return fmt.Errorf("maximum expiration time is %s",
			format.Duration(imdb.MaximumExpirationDuration))
	}
	return nil
}

// checkImage returns true if the image exists.
func (imdb *ImageDataBase) checkImage(name string) bool {
	return imdb.GetImage(name) != nil
}

// This must be called with the lock held.
func (imdb *ImageDataBase) checkPermissions(imageName string, img *imageType,
	authInfo *srpc.AuthInformation) error {
	if authInfo == nil {
		return errNoAuthInfo
	}
	if authInfo.HaveMethodAccess {
		return nil
	}
	if authInfo.Username != "" && img != nil && img.image != nil {
		if img.image.CreatedBy == authInfo.Username ||
			img.image.CreatedFor == authInfo.Username {
			return nil
		}
		if _, ok := img.ownerUsers[authInfo.Username]; ok {
			return nil
		}
		for group := range authInfo.GroupList {
			if _, ok := img.ownerGroups[group]; ok {
				return nil
			}
		}
	}
	dirname := filepath.Dir(imageName)
	if directoryMetadata, ok := imdb.directoryMap[dirname]; !ok {
		return fmt.Errorf("no metadata for: \"%s\"", dirname)
	} else if directoryMetadata.OwnerGroup != "" {
		if _, ok := authInfo.GroupList[directoryMetadata.OwnerGroup]; ok {
			return nil
		}
	}
	return errNoAccess
}

func (imdb *ImageDataBase) chownDirectory(dirname, ownerGroup string,
	authInfo *srpc.AuthInformation) error {
	dirname = filepath.Clean(dirname)
	imdb.Lock()
	defer imdb.Unlock()
	directoryMetadata, ok := imdb.directoryMap[dirname]
	if !ok {
		return fmt.Errorf("no metadata for: \"%s\"", dirname)
	}
	if err := imdb.checkChown(dirname, ownerGroup, authInfo); err != nil {
		return err
	}
	directoryMetadata.OwnerGroup = ownerGroup
	return imdb.updateDirectoryMetadata(
		image.Directory{Name: dirname, Metadata: directoryMetadata})
}

func (imdb *ImageDataBase) getImages(imageNames []string,
	ignoreMissing bool) ([]*image.Image, error) {
	imdb.RLock()
	defer imdb.RUnlock()
	images := make([]*image.Image, 0, len(imageNames))
	for _, imageName := range imageNames {
		if _, img := imdb.getImageForReadWithLock(imageName); img == nil {
			if !ignoreMissing {
				return nil, fmt.Errorf("unknown image: %s", imageName)
			}
			images = append(images, nil)
		} else {
			images = append(images, img)
		}
	}
	return images, nil
}

// prepareToWrite returns an error if the image already exists or is being
// written, otherwise it marks the image as being written and returns nil.
// The write lock is grabbed and released.
func (imdb *ImageDataBase) prepareToWrite(name string) error {
	imdb.Lock()
	defer imdb.Unlock()
	if img, ok := imdb.imageMap[name]; ok {
		if img == nil {
			return fmt.Errorf("image: %s already being written", name)
		}
		return fmt.Errorf("image: %s already exists", name)
	}
	imdb.imageMap[name] = nil
	return nil
}

// This must be called with the lock held.
func (imdb *ImageDataBase) updateDirectoryMetadata(
	directory image.Directory) error {
	oldDirectoryMetadata, ok := imdb.directoryMap[directory.Name]
	if ok && directory.Metadata == oldDirectoryMetadata {
		return nil
	}
	if err := imdb.updateDirectoryMetadataFile(directory); err != nil {
		return err
	}
	imdb.directoryMap[directory.Name] = directory.Metadata
	imdb.mkdirNotifiers.sendMakeDirectory(directory, imdb.Logger)
	return nil
}

func (imdb *ImageDataBase) updateDirectoryMetadataFile(
	directory image.Directory) error {
	filename := filepath.Join(imdb.BaseDirectory, directory.Name, metadataFile)
	_, ok := imdb.directoryMap[directory.Name]
	if directory.Metadata == (image.DirectoryMetadata{}) {
		if !ok {
			return nil
		}
		return os.Remove(filename)
	}
	file, err := fsutil.CreateRenamingWriter(filename, fsutil.PublicFilePerms)
	if err != nil {
		return err
	}
	if err := writeDirectoryMetadata(file, directory.Metadata); err != nil {
		file.Abort()
		file.Close()
		return err
	}
	return file.Close()
}

func writeDirectoryMetadata(file io.Writer,
	directoryMetadata image.DirectoryMetadata) error {
	w := bufio.NewWriter(file)
	writer := fsutil.NewChecksumWriter(w)
	if err := gob.NewEncoder(writer).Encode(directoryMetadata); err != nil {
		return err
	}
	if err := writer.WriteChecksum(); err != nil {
		return err
	}
	return w.Flush()
}

func (imdb *ImageDataBase) countDirectories() uint {
	imdb.RLock()
	defer imdb.RUnlock()
	return uint(len(imdb.directoryMap))
}

func (imdb *ImageDataBase) countImages() uint {
	imdb.RLock()
	defer imdb.RUnlock()
	// Since this is invalid the moment we return, don't worry about images
	// being deleted.
	return uint(len(imdb.imageMap))
}

func (imdb *ImageDataBase) deleteDirectory(name string,
	authInfo *srpc.AuthInformation) error {
	if authInfo == nil {
		return errNoAuthInfo
	}
	imdb.Lock()
	defer imdb.Unlock()
	if _, ok := imdb.directoryMap[name]; !ok {
		return errors.New("directory: " + name + " does not exist")
	} else {
		dirname := filepath.Join(imdb.BaseDirectory, name)
		filenames, err := fsutil.ReadDirnames(dirname, false)
		if err != nil {
			return err
		}
		if len(filenames) > 1 {
			return fmt.Errorf("directory not empty")
		}
		if len(filenames) == 1 {
			if filenames[0] != metadataFile {
				return fmt.Errorf("directory not empty")
			}
			filename := filepath.Join(dirname, metadataFile)
			if err := os.Remove(filename); err != nil {
				return err
			}
		}
		if err := os.Remove(dirname); err != nil {
			return err
		}
		delete(imdb.directoryMap, name)
		imdb.rmdirNotifiers.sendPlain(name, "rmdir", imdb.Logger)
		return nil
	}
}

func (imdb *ImageDataBase) deleteImage(name string,
	authInfo *srpc.AuthInformation) error {
	imdb.Lock()
	img, err := imdb.getImageForWriteWithLock(name, authInfo)
	if err != nil {
		imdb.Unlock()
		return err
	}
	// Always drop the image, as a failed truncation may leave it corrupted.
	img.deleting = true
	imdb.deleteNotifiers.sendPlain(name, "delete", imdb.Logger)
	imdb.Unlock() // Release lock for file-system operation.
	filename := filepath.Join(imdb.BaseDirectory, name)
	err = os.Truncate(filename, 0)
	imdb.Lock()
	imdb.deleteImageAndUpdateUnreferencedObjectsList(name)
	imdb.Unlock()
	if err != nil {
		imdb.Logger.Printf("image: %s removed but truncate failed: %s\n",
			name, err)
		// Let the caller know if something went wrong.
		return fmt.Errorf("image: %s removed but truncate failed: %s",
			name, err)
	}
	return nil
}

// This must be called with the main lock held.
func (imdb *ImageDataBase) deleteImageAndUpdateUnreferencedObjectsList(
	name string) {
	img, _ := imdb.getImageWithLock(name)
	delete(imdb.imageMap, name)
	imdb.Params.ObjectServer.AdjustRefcounts(false, img.image)
}

func (imdb *ImageDataBase) doWithPendingImage(img *image.Image,
	doFunc func() error) error {
	imdb.pendingImageLock.Lock()
	defer imdb.pendingImageLock.Unlock()
	return doFunc()
}

func (imdb *ImageDataBase) findLatestImage(
	request proto.FindLatestImageRequest) (string, error) {
	imdb.RLock()
	defer imdb.RUnlock()
	if _, ok := imdb.directoryMap[request.DirectoryName]; !ok {
		return "", errors.New("unknown directory: " + request.DirectoryName)
	}
	var previousCreateTime time.Time
	var imageName string
	tagMatcher := tagmatcher.New(request.TagsToMatch, false)
	for name, img := range imdb.imageMap {
		if img == nil || img.deleting {
			continue
		}
		if request.IgnoreExpiringImages && !img.image.ExpiresAt.IsZero() {
			continue
		}
		// First filter out images we don't want.
		if filepath.Dir(name) != request.DirectoryName {
			continue
		}
		if request.BuildCommitId != "" &&
			request.BuildCommitId != img.image.BuildCommitId &&
			request.BuildCommitId != img.image.BuildBranch {
			continue
		}
		if !tagMatcher.MatchEach(img.image.Tags) {
			continue
		}
		// Select newer image after filtering.
		if img.image.CreatedOn.After(previousCreateTime) {
			imageName = name
			previousCreateTime = img.image.CreatedOn
		}
	}
	return imageName, nil
}

func (imdb *ImageDataBase) getImageArchive(name string) ([]byte, error) {
	img := imdb.GetImage(name)
	if img == nil {
		return nil, fmt.Errorf("image: %s does not exist", name)
	}
	secret, err := imdb.getSecret()
	if err != nil {
		return nil, err
	}
	archiveData := &bytes.Buffer{}
	mac := hmac.New(sha512.New, secret)
	writer := io.MultiWriter(archiveData, mac)
	err = gob.NewEncoder(writer).Encode(proto.ImageArchive{
		ImageName: name,
		Image:     *img,
	})
	if err != nil {
		return nil, err
	}
	if _, err := archiveData.Write(mac.Sum(nil)); err != nil {
		return nil, err
	}
	return archiveData.Bytes(), nil
}

func (imdb *ImageDataBase) getImageFileChecksum(name string) []byte {
	img, _ := imdb.getImageForRead(name, false)
	if img != nil {
		return img.fileChecksum
	}
	return nil
}

// getImageForRead will return an image for read-only purposes. It returns
// nil, nil if the image does not exist or is being deleted.
// If makeCopy is true, a copy of *image.Image is made, so that mutable fields
// like ExpiresAt do not change.
// It will grab and release the lock.
func (imdb *ImageDataBase) getImageForRead(name string, makeCopy bool) (
	*imageType, *image.Image) {
	imdb.RLock()
	defer imdb.RUnlock()
	img, imag := imdb.getImageForReadWithLock(name)
	if !makeCopy || imag == nil {
		return img, imag
	}
	imagCopy := *imag
	return img, &imagCopy
}

// getImageForReadWithLock will return an image for read-only purposes. It
// returns nil, nil if the image does not exist or is being deleted.
func (imdb *ImageDataBase) getImageForReadWithLock(name string) (
	*imageType, *image.Image) {
	img, _ := imdb.getImageWithLock(name)
	if img == nil || img.deleting {
		return nil, nil
	}
	return img, img.image
}

// getImageForWriteWithLock will return an image for write purposes. It returns
// an error if the image does not exist or cannot be written to.
func (imdb *ImageDataBase) getImageForWriteWithLock(name string,
	authInfo *srpc.AuthInformation) (*imageType, error) {
	img, ok := imdb.getImageWithLock(name)
	if !ok {
		return nil, fmt.Errorf("image: %s does not exist", name)
	} else if img == nil {
		return nil, fmt.Errorf("image: %s is being written", name)
	} else if img.deleting {
		return nil, fmt.Errorf("image: %s is being deleted", name)
	} else if img.modifying {
		return nil, fmt.Errorf("image: %s is being modified", name)
	} else if err := imdb.checkPermissions(name, img, authInfo); err != nil {
		return nil, err
	}
	return img, nil
}

// getImageWithLock will return an *imageType and whether the map entry
// exists. It will return nil, true if the image is being written.
// This is the lowest-level interface.
func (imdb *ImageDataBase) getImageWithLock(name string) (
	*imageType, bool) {
	img, ok := imdb.imageMap[name]
	return img, ok
}

func (imdb *ImageDataBase) getImageComputedFiles(name string) (
	[]filesystem.ComputedFile, bool) {
	img, _ := imdb.getImageForRead(name, false)
	if img == nil {
		return nil, false
	}
	return img.computedFiles, true
}

func (imdb *ImageDataBase) getImageInodes(imageName string,
	filenames []filesystem.Filename) (proto.GetImageInodesResponse, error) {
	imdb.Lock()
	_img, _ := imdb.getImageForReadWithLock(imageName)
	if _img == nil {
		imdb.Unlock()
		return proto.GetImageInodesResponse{}, nil
	}
	img := _img.image
	filenameToInodeTable := img.FileSystem.FilenameToInodeTable()
	if _img.numLinksTable == nil {
		_img.numLinksTable = img.FileSystem.BuildNumLinksTable()
	}
	imdb.Unlock()
	inodeNumbers := make(map[filesystem.Filename]filesystem.InodeNumber,
		len(filenames))
	inodeTable := make(map[filesystem.InodeNumber]filesystem.GenericInode)
	numLinksTable := make(map[filesystem.InodeNumber]uint)
	for _, filename := range filenames {
		inum, ok := filenameToInodeTable[string(filename)]
		if !ok {
			continue
		}
		inodeNumber := filesystem.InodeNumber(inum)
		inodeNumbers[filename] = inodeNumber
		inodeTable[inodeNumber] = img.FileSystem.InodeTable[inum]
		numLinksTable[inodeNumber] = uint(_img.numLinksTable[inum])
	}
	return proto.GetImageInodesResponse{
		ImageExists:  true,
		InodeNumbers: inodeNumbers,
		Inodes:       inodeTable,
		NumLinks:     numLinksTable,
	}, nil
}

func (imdb *ImageDataBase) getImageUsageEstimate(name string) (uint64, bool) {
	img, _ := imdb.getImageForRead(name, false)
	if img == nil {
		return 0, false
	}
	return img.usageEstimate, true
}

func (imdb *ImageDataBase) getSecret() ([]byte, error) {
	imdb.secretLock.Lock()
	defer imdb.secretLock.Unlock()
	if len(imdb.secret) > 0 {
		return imdb.secret, nil
	}
	filename := filepath.Join(imdb.BaseDirectory, ".secret")
	secret, err := os.ReadFile(filename)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if len(secret) > 0 {
		imdb.secret = secret
		return imdb.secret, nil
	}
	secret = make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	err = os.WriteFile(filename, secret, fsutil.PrivateFilePerms)
	if err != nil {
		return nil, err
	}
	imdb.secret = secret
	return imdb.secret, nil
}

func (imdb *ImageDataBase) listDirectories() []image.Directory {
	imdb.RLock()
	defer imdb.RUnlock()
	directories := make([]image.Directory, 0, len(imdb.directoryMap))
	for name, metadata := range imdb.directoryMap {
		directories = append(directories,
			image.Directory{Name: name, Metadata: metadata})
	}
	return directories
}

func (imdb *ImageDataBase) listImages(
	request proto.ListSelectedImagesRequest) []string {
	tagMatcher := tagmatcher.New(request.TagsToMatch, false)
	directoryMatcher := newDirectoryMatcher(request.DirectoryName)
	imdb.RLock()
	defer imdb.RUnlock()
	names := make([]string, 0)
	for name, img := range imdb.imageMap {
		if img == nil || img.deleting {
			continue
		}
		if request.IgnoreExpiringImages && !img.image.ExpiresAt.IsZero() {
			continue
		}
		if !tagMatcher.MatchEach(img.image.Tags) {
			continue
		}
		if !directoryMatcher(name) {
			continue
		}
		names = append(names, name)
	}
	return names
}

// newDirectoryMatcher returns a predicate matching image names by directory.
func newDirectoryMatcher(directoryName string) func(name string) bool {
	switch {
	case directoryName == "" || directoryName == ".":
		return func(string) bool { return true }
	case strings.HasSuffix(directoryName, "/"):
		dir := strings.TrimSuffix(directoryName, "/")
		return func(name string) bool { return filepath.Dir(name) == dir }
	default:
		prefix := directoryName + "/"
		return func(name string) bool { return strings.HasPrefix(name, prefix) }
	}
}

func (imdb *ImageDataBase) makeDirectory(directory image.Directory,
	authInfo *srpc.AuthInformation, userRpc bool) error {
	if path.Clean(directory.Name) != directory.Name {
		return errors.New("name is not clean")
	}
	imdb.Lock()
	defer imdb.Unlock()
	return imdb.makeDirectoryWithLock(directory, authInfo, userRpc)
}

func (imdb *ImageDataBase) makeDirectoryAll(dirname string,
	authInfo *srpc.AuthInformation) error {
	if path.Clean(dirname) != dirname {
		return errors.New("name is not clean")
	}
	if err := validateName(dirname); err != nil {
		return err
	}
	imdb.Lock()
	defer imdb.Unlock()
	return imdb.makeDirectoryAllRecurse(dirname, authInfo)
}

func (imdb *ImageDataBase) makeDirectoryAllRecurse(dirname string,
	authInfo *srpc.AuthInformation) error {
	if dirname == "." {
		return nil
	}
	if _, ok := imdb.directoryMap[dirname]; ok {
		return nil
	}
	parentDir := path.Dir(dirname)
	if err := imdb.makeDirectoryAllRecurse(parentDir, authInfo); err != nil {
		return err
	}
	return imdb.makeDirectoryWithLock(image.Directory{Name: dirname}, authInfo,
		true)
}

func (imdb *ImageDataBase) makeDirectoryWithLock(directory image.Directory,
	authInfo *srpc.AuthInformation, userRpc bool) error {
	if !userRpc && directory.Name == "." {
		// OK: needed for replication.
	} else if err := validateName(directory.Name); err != nil {
		return err
	}
	directory.Name = filepath.Clean(directory.Name)
	pathname := filepath.Join(imdb.BaseDirectory, directory.Name)
	oldDirectoryMetadata, ok := imdb.directoryMap[directory.Name]
	if userRpc {
		if authInfo == nil {
			return errNoAuthInfo
		}
		if ok {
			return fmt.Errorf("directory: %s already exists", directory.Name)
		}
		directory.Metadata = oldDirectoryMetadata
		parentMetadata, ok := imdb.directoryMap[filepath.Dir(directory.Name)]
		if !ok {
			return fmt.Errorf("no metadata for: %s",
				filepath.Dir(directory.Name))
		}
		if !authInfo.HaveMethodAccess {
			if parentMetadata.OwnerGroup == "" {
				return errNoAccess
			}
			if _, ok := authInfo.GroupList[parentMetadata.OwnerGroup]; !ok {
				return fmt.Errorf("no membership of %s group",
					parentMetadata.OwnerGroup)
			}
		}
		directory.Metadata.OwnerGroup = parentMetadata.OwnerGroup
	}
	if e := os.Mkdir(pathname, fsutil.DirPerms); e != nil && !os.IsExist(e) {
		return e
	}
	return imdb.updateDirectoryMetadata(directory)
}

func (imdb *ImageDataBase) registerAddNotifier() <-chan string {
	channel := make(chan string, 1)
	imdb.Lock()
	defer imdb.Unlock()
	imdb.addNotifiers[channel] = channel
	return channel
}

func (imdb *ImageDataBase) registerDeleteDirectoryNotifier() <-chan string {
	channel := make(chan string, 1)
	imdb.Lock()
	defer imdb.Unlock()
	imdb.rmdirNotifiers[channel] = channel
	return channel
}

func (imdb *ImageDataBase) registerDeleteNotifier() <-chan string {
	channel := make(chan string, 1)
	imdb.Lock()
	defer imdb.Unlock()
	imdb.deleteNotifiers[channel] = channel
	return channel
}

func (imdb *ImageDataBase) registerMakeDirectoryNotifier() <-chan image.Directory {
	channel := make(chan image.Directory, 1)
	imdb.Lock()
	defer imdb.Unlock()
	imdb.mkdirNotifiers[channel] = channel
	return channel
}

func (imdb *ImageDataBase) restoreImageFromArchive(
	req proto.RestoreImageFromArchiveRequest,
	authInfo *srpc.AuthInformation) error {
	secret, err := imdb.getSecret()
	if err != nil {
		return err
	}
	mac := hmac.New(sha512.New, secret)
	if len(req.ArchiveData) <= mac.Size() {
		return errors.New("archive too short")
	}
	payload := req.ArchiveData[:len(req.ArchiveData)-mac.Size()]
	providedMac := req.ArchiveData[len(req.ArchiveData)-mac.Size():]
	mac.Write(payload)
	expectedMac := mac.Sum(nil)
	var imageArchive proto.ImageArchive
	err = gob.NewDecoder(bytes.NewReader(payload)).Decode(&imageArchive)
	if err != nil {
		return err
	}
	img := &imageArchive.Image
	if err := img.FileSystem.RebuildInodePointers(); err != nil {
		return err
	}
	if err := img.Verify(); err != nil {
		return err
	}
	if err := img.VerifyObjects(imdb.Params.ObjectServer); err != nil {
		return err
	}
	if !img.ExpiresAt.IsZero() {
		if waitTime := time.Until(img.ExpiresAt); waitTime >= 0 {
			return fmt.Errorf("cannot restore for: %s",
				format.Duration(waitTime))
		}
		if err := imdb.checkExpiration(req.ExpiresAt, authInfo); err != nil {
			return err
		}
		img.ExpiresAt = req.ExpiresAt
	}
	if err := imdb.prepareToWrite(imageArchive.ImageName); err != nil {
		return err
	}
	doCleanup := true
	defer func() {
		if doCleanup {
			imdb.Lock()
			delete(imdb.imageMap, imageArchive.ImageName)
			imdb.Unlock()
		}
	}()
	checksumMatches := hmac.Equal(providedMac, expectedMac)
	if !checksumMatches {
		img.CreatedBy = authInfo.Username
		img.CreatedOn = time.Now()
	}
	err = imdb.writeImage(imageArchive.ImageName, img, !checksumMatches)
	if err != nil {
		if !checksumMatches && os.IsExist(err) {
			return fmt.Errorf("HMAC mismatch: expected: %x, provided: %x",
				expectedMac, providedMac)
		}
		return err
	}
	doCleanup = false
	if authInfo == nil || authInfo.Username == "" {
		imdb.Logger.Printf("RestoreImageFromArchive(%s)\n",
			imageArchive.ImageName)
	} else {
		imdb.Logger.Printf("RestoreImageFromArchive(%s) by %s\n",
			imageArchive.ImageName, authInfo.Username)
	}
	return nil
}

func (imdb *ImageDataBase) unregisterAddNotifier(channel <-chan string) {
	imdb.Lock()
	defer imdb.Unlock()
	delete(imdb.addNotifiers, channel)
}

func (imdb *ImageDataBase) unregisterDeleteDirectoryNotifier(
	channel <-chan string) {
	imdb.Lock()
	defer imdb.Unlock()
	delete(imdb.rmdirNotifiers, channel)
}

func (imdb *ImageDataBase) unregisterDeleteNotifier(channel <-chan string) {
	imdb.Lock()
	defer imdb.Unlock()
	delete(imdb.deleteNotifiers, channel)
}

func (imdb *ImageDataBase) unregisterMakeDirectoryNotifier(
	channel <-chan image.Directory) {
	imdb.Lock()
	defer imdb.Unlock()
	delete(imdb.mkdirNotifiers, channel)
}

// Write the specified image and update refcounts, assuming other writers are
// blocked and validation checks have been performed.
func (imdb *ImageDataBase) writeImage(name string, img *image.Image,
	exclusive bool) error {
	filename := filepath.Join(imdb.BaseDirectory, name)
	fileChecksum, err := writeImage(filename, img, exclusive)
	if err != nil {
		return err
	}
	if err := imdb.Params.ObjectServer.AdjustRefcounts(true, img); err != nil {
		os.Remove(filename)
		return err
	}
	imageEntry := &imageType{
		computedFiles: img.FileSystem.GetComputedFiles(),
		fileChecksum:  fileChecksum,
		image:         img,
		ownerGroups:   stringutil.ConvertListToMap(img.OwnerGroups, false),
		ownerUsers:    stringutil.ConvertListToMap(img.OwnerUsers, false),
		usageEstimate: img.FileSystem.EstimateUsage(0),
	}
	imdb.Lock()
	imdb.imageMap[name] = imageEntry
	imdb.addNotifiers.sendPlain(name, "add", imdb.Logger)
	imdb.Unlock()
	imdb.scheduleExpiration(imageEntry, name)
	return nil
}

// This must be called with the modifying flag set to true.
// The file checksum and an error are returned.
func (imdb *ImageDataBase) writeNewExpiration(name string,
	oldImage *image.Image, expiresAt time.Time) ([]byte, error) {
	img := *oldImage
	img.ExpiresAt = expiresAt
	filename := filepath.Join(imdb.BaseDirectory, name)
	return writeImage(filename, &img, false)
}

func (n notifiers) sendPlain(name string, operation string,
	logger log.Logger) {
	if len(n) < 1 {
		return
	} else {
		plural := "s"
		if len(n) < 2 {
			plural = ""
		}
		logger.Printf("Sending %s notification to: %d listener%s\n",
			operation, len(n), plural)
	}
	for _, sendChannel := range n {
		go func(channel chan<- string) {
			channel <- name
		}(sendChannel)
	}
}

func (n makeDirectoryNotifiers) sendMakeDirectory(dir image.Directory,
	logger log.Logger) {
	if len(n) < 1 {
		return
	} else {
		plural := "s"
		if len(n) < 2 {
			plural = ""
		}
		logger.Printf("Sending mkdir notification to: %d listener%s\n",
			len(n), plural)
	}
	for _, sendChannel := range n {
		go func(channel chan<- image.Directory) {
			channel <- dir
		}(sendChannel)
	}
}
