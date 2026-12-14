package builder

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/ioutil"
	stdlog "log"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/Cloud-Foundations/Dominator/lib/expand"
	"github.com/Cloud-Foundations/Dominator/lib/filesystem"
	"github.com/Cloud-Foundations/Dominator/lib/filesystem/util"
	"github.com/Cloud-Foundations/Dominator/lib/filter"
	"github.com/Cloud-Foundations/Dominator/lib/format"
	"github.com/Cloud-Foundations/Dominator/lib/fsutil"
	"github.com/Cloud-Foundations/Dominator/lib/gitutil"
	"github.com/Cloud-Foundations/Dominator/lib/image"
	"github.com/Cloud-Foundations/Dominator/lib/json"
	"github.com/Cloud-Foundations/Dominator/lib/log"
	objectclient "github.com/Cloud-Foundations/Dominator/lib/objectserver/client"
	"github.com/Cloud-Foundations/Dominator/lib/srpc"
	"github.com/Cloud-Foundations/Dominator/lib/tags"
	"github.com/Cloud-Foundations/Dominator/lib/triggers"
	"github.com/Cloud-Foundations/Dominator/lib/wsyscall"
	proto "github.com/Cloud-Foundations/Dominator/proto/imaginator"
)

type gitInfoType struct {
	branch   string
	commitId string
	gitUrl   string // No variable expansion applied.
}

func (stream *imageStreamType) build(b *Builder, client srpc.ClientI,
	request proto.BuildImageRequest, buildLog buildLogger) (
	*image.Image, error) {
	manifestDirectory, gitInfo, err := stream.getManifest(b, request.StreamName,
		request.GitBranch, request.Variables, buildLog)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(manifestDirectory)
	ctx, cancel := makeContext2(b.maximumBuildDuration,
		request.MaximumBuildDuration)
	defer cancel()
	bindMounts := convertBindMounts(b.bindMounts)
	if b.cache.BaseDirectory != "" && b.cache.MountPoint != "" {
		sourceDir := filepath.Join(b.cache.BaseDirectory,
			filepath.Clean(request.StreamName))
		if err := os.MkdirAll(sourceDir, fsutil.DirPerms); err != nil {
			return nil, err
		}
		bindMounts = append(bindMounts, bindMountType{
			source:   sourceDir,
			target:   b.cache.MountPoint,
			writable: true,
		})
	}
	img, err := buildImageFromManifest(ctx, client, manifestDirectory, request,
		bindMounts, stream, gitInfo, b.mtimesCopyFilter,
		b.enableDefaultInheritance, buildLog, b.logger)
	if err != nil {
		return nil, err
	}
	if b.cache.BaseDirectory != "" && b.cache.MountPoint != "" {
		sourceDir := filepath.Join(b.cache.BaseDirectory,
			filepath.Clean(request.StreamName))
		err := trimDirectory(sourceDir, b.cache.SizeLimit, buildLog)
		if err != nil {
			return nil, err
		}
	}
	return img, nil
}

func (stream *imageStreamType) getenv() map[string]string {
	envTable := make(map[string]string, len(stream.Variables)+3)
	for key, value := range stream.Variables {
		envTable[key] = expand.Expression(value, func(name string) string {
			if name == "IMAGE_STREAM" {
				return stream.name
			}
			return ""
		})
	}
	envTable["ARCH"] = runtime.GOARCH // Need this here for variable expansion.
	envTable["IMAGE_STREAM"] = stream.name
	envTable["IMAGE_STREAM_DIRECTORY_NAME"] = filepath.Dir(stream.name)
	envTable["IMAGE_STREAM_LEAF_NAME"] = filepath.Base(stream.name)
	for index, component := range strings.Split(stream.name, "/") {
		envTable[fmt.Sprintf("IMAGE_STREAM_%d", index)] = component
	}
	return envTable
}

// getManifestLocation will expand variables and return the actual manifest
// location. These data may include secrets (i.e. username and password).
// If b is nil then secret variables are not expanded and thus the returned
// data do not contain secrets but may be incorrect.
func (stream *imageStreamType) getManifestLocation(b *Builder,
	variables map[string]string) manifestLocationType {
	var variableFunc func(string) string
	if b == nil {
		variableFunc = func(name string) string {
			return stream.getenv()[name]
		}
	} else {
		variableFunc = b.getVariableFunc(stream.getenv(), variables)
	}
	return manifestLocationType{
		directory: expand.Expression(stream.ManifestDirectory, variableFunc),
		url:       expand.Expression(stream.ManifestUrl, variableFunc),
	}
}

func (stream *imageStreamType) getManifest(b *Builder, streamName string,
	gitBranch string, variables map[string]string,
	buildLog io.Writer) (string, *gitInfoType, error) {
	if gitBranch == "" {
		gitBranch = "master"
	}
	manifestRoot, err := makeTempDirectory("",
		strings.Replace(streamName, "/", "_", -1)+".manifest")
	if err != nil {
		return "", nil, err
	}
	doCleanup := true
	defer func() {
		if doCleanup {
			os.RemoveAll(manifestRoot)
		}
	}()
	manifestLocation := stream.getManifestLocation(b, variables)
	if rootDir, err := urlToLocal(manifestLocation.url); err != nil {
		return "", nil, err
	} else if rootDir != "" {
		if gitBranch != "master" {
			return "", nil,
				fmt.Errorf("branch: %s is not master", gitBranch)
		}
		sourceTree := filepath.Join(rootDir, manifestLocation.directory)
		fmt.Fprintf(buildLog, "Copying manifest tree: %s\n", sourceTree)
		if err := fsutil.CopyTree(manifestRoot, sourceTree); err != nil {
			return "", nil, fmt.Errorf("error copying manifest: %s", err)
		}
		doCleanup = false
		return manifestRoot, nil, nil
	}
	var patterns []string
	if manifestLocation.directory != "" {
		patterns = append(patterns, manifestLocation.directory+"/*")
	}
	err = gitShallowClone(manifestRoot, manifestLocation.url,
		stream.ManifestUrl, gitBranch, patterns, buildLog)
	if err != nil {
		return "", nil, err
	}
	gitDirectory := filepath.Join(manifestRoot, ".git")
	var gitInfo *gitInfoType
	// The specified branch/tag/commit will be in the "master" branch in the
	// cloned repository.
	commitId, err := gitutil.GetCommitIdOfRef(manifestRoot, "HEAD")
	if err != nil {
		return "", nil, err
	} else {
		gitInfo = &gitInfoType{
			branch:   gitBranch,
			commitId: commitId,
			gitUrl:   stream.ManifestUrl,
		}
	}
	if err := os.RemoveAll(gitDirectory); err != nil {
		return "", nil, err
	}
	if manifestLocation.directory != "" {
		manifestDirectory := filepath.Join(manifestRoot,
			manifestLocation.directory)
		if fi, err := os.Stat(manifestDirectory); err != nil {
			if os.IsNotExist(err) {
				return "", nil, fmt.Errorf("%s does not exist in repository",
					manifestLocation.directory)
			}
			return "", nil, err
		} else if !fi.IsDir() {
			return "", nil, fmt.Errorf(
				"%s exists in repository but is not a directory",
				manifestLocation.directory)
		}
		// Move manifest directory into manifestRoot, remove anything else.
		err := os.Rename(manifestDirectory, gitDirectory)
		if err != nil {
			return "", nil, err
		}
		filenames, err := listDirectory(manifestRoot)
		if err != nil {
			return "", nil, err
		}
		for _, filename := range filenames {
			if filename == ".git" {
				continue
			}
			err := os.RemoveAll(filepath.Join(manifestRoot, filename))
			if err != nil {
				return "", nil, err
			}
		}
		filenames, err = listDirectory(gitDirectory)
		if err != nil {
			return "", nil, err
		}
		for _, filename := range filenames {
			err := os.Rename(filepath.Join(gitDirectory, filename),
				filepath.Join(manifestRoot, filename))
			if err != nil {
				return "", nil, err
			}
		}
		if err := os.Remove(gitDirectory); err != nil {
			return "", nil, err
		}
	}
	doCleanup = false
	return manifestRoot, gitInfo, nil
}

func (stream *imageStreamType) getSourceImage(b *Builder, buildLog io.Writer) (
	string, string, *gitInfoType, []byte, *manifestConfigType, error) {
	manifestDirectory, gitInfo, err := stream.getManifest(stream.builder,
		stream.name, "", nil, buildLog)
	if err != nil {
		return "", "", nil, nil, nil, err
	}
	doRemove := true
	defer func() {
		if doRemove {
			os.RemoveAll(manifestDirectory)
		}
	}()
	manifestFilename := filepath.Join(manifestDirectory, "manifest")
	manifestBytes, err := ioutil.ReadFile(manifestFilename)
	if err != nil {
		return "", "", nil, nil, nil, err
	}
	var manifest manifestConfigType
	if err := json.Read(bytes.NewReader(manifestBytes), &manifest); err != nil {
		return "", "", nil, nil, nil, err
	}
	vGetter := variablesGetter(stream.getenv()).copy()
	expandedVariables := expandVariables(manifest.Variables, vGetter)
	vGetter.merge(expandedVariables)
	sourceImageName := expand.Expression(manifest.SourceImage,
		func(name string) string {
			return vGetter[name]
		})
	doRemove = false
	return manifestDirectory, sourceImageName, gitInfo, manifestBytes,
		&manifest, nil
}

func listDirectory(directoryName string) ([]string, error) {
	directory, err := os.Open(directoryName)
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	filenames, err := directory.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	return filenames, nil
}

func buildImageFromManifest(ctx context.Context, client srpc.ClientI,
	manifestDir string, request proto.BuildImageRequest,
	bindMounts []bindMountType, envGetter environmentGetter,
	gitInfo *gitInfoType, mtimesCopyFilter *filter.Filter,
	enableDefaultInheritance bool, buildLog buildLogger,
	logger log.Logger) (*image.Image, error) {
	// First load all the various manifest files (fail early on error).
	computedFilesList, addComputedFiles, err := loadComputedFiles(manifestDir)
	if err != nil {
		return nil, err
	}
	imageFilter, addFilter, sparseFilter, err := loadFilter(manifestDir)
	if err != nil {
		return nil, err
	}
	if imageFilter != nil {
		if lines := imageFilter.ListUnoptimised(); len(lines) > 0 {
			fmt.Fprintln(buildLog,
				"The following filter expressions are unoptimised:")
			for _, line := range lines {
				fmt.Fprintln(buildLog, line)
			}
		}
	}
	owners, err := loadOwners(manifestDir)
	if err != nil {
		return nil, err
	}
	tgs, err := loadTags(manifestDir)
	if err != nil {
		return nil, err
	}
	imageTriggers, addTriggers, err := loadTriggers(manifestDir)
	if err != nil {
		return nil, err
	}
	// Read unexpanded, to pick up the variables the manifest declares.
	rawManifestConfig, err := readManifestFile(manifestDir, nil)
	if err != nil {
		return nil, err
	}
	rootDir, err := makeTempDirectory("",
		strings.Replace(request.StreamName, "/", "_", -1)+".root")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(rootDir)
	fmt.Fprintf(buildLog, "Created image working directory: %s\n", rootDir)
	// Prevent /proc/self/mountinfo in the containment from seeing host mounts.
	if err := wsyscall.Mount("none", rootDir, "tmpfs", 0, ""); err != nil {
		return nil, fmt.Errorf("error mounting tmpfs on: %s: %s", rootDir, err)
	}
	fmt.Fprintf(buildLog, "Mounted tmpfs on: %s\n", rootDir)
	defer wsyscall.Unmount(rootDir, 0)
	vGetter := variablesGetter(envGetter.getenv()).copy()
	expandedVariables := expandVariables(rawManifestConfig.Variables,
		vGetter)
	vGetter.merge(expandedVariables)
	vGetter.merge(request.Variables)
	if gitInfo != nil {
		vGetter.add("MANIFEST_GIT_COMMIT_ID", gitInfo.commitId)
	}
	vGetter.add("REQUESTED_GIT_BRANCH", request.GitBranch)
	request.Variables = vGetter
	manifest, err := unpackImageAndProcessManifest(ctx, client, manifestDir,
		request.MaxSourceAge, rootDir, bindMounts, false, vGetter, buildLog,
		logger)
	if err != nil {
		return nil, err
	}
	ctimeResolution, err := getCtimeResolution()
	if err != nil {
		return nil, err
	}
	time.Sleep(ctimeResolution)
	fmt.Fprintf(buildLog, "Waited %s (Ctime resolution)\n",
		format.Duration(ctimeResolution))
	if fi, err := os.Lstat(filepath.Join(manifestDir, "tests")); err == nil {
		if fi.IsDir() {
			testsDir := filepath.Join(rootDir, "tests", request.StreamName)
			if err := os.MkdirAll(testsDir, fsutil.DirPerms); err != nil {
				return nil, err
			}
			err := copyFiles(manifestDir, "tests", testsDir, buildLog)
			if err != nil {
				return nil, err
			}
		}
	}
	// With enableDefaultInheritance, the sourceImage value is inherited only
	// when no local file is present. An explicit file still overrides, and
	// .add files merge as before.
	if addComputedFiles {
		computedFilesList = util.MergeComputedFiles(
			manifest.sourceImageInfo.computedFiles, computedFilesList)
	} else if enableDefaultInheritance && computedFilesList == nil {
		computedFilesList = manifest.sourceImageInfo.computedFiles
	}
	if addFilter {
		mergeableFilter := &filter.MergeableFilter{}
		mergeableFilter.Merge(manifest.sourceImageInfo.filter)
		mergeableFilter.Merge(imageFilter)
		imageFilter = mergeableFilter.ExportFilter()
	} else if enableDefaultInheritance && imageFilter == nil && !sparseFilter {
		imageFilter = manifest.sourceImageInfo.filter
	}
	if addTriggers {
		mergeableTriggers := &triggers.MergeableTriggers{}
		mergeableTriggers.Merge(manifest.sourceImageInfo.triggers)
		mergeableTriggers.Merge(imageTriggers)
		imageTriggers = mergeableTriggers.ExportTriggers()
	} else if enableDefaultInheritance && imageTriggers == nil {
		imageTriggers = manifest.sourceImageInfo.triggers
	}
	if manifest.mtimesCopyFilter != nil {
		mtimesCopyFilter = manifest.mtimesCopyFilter
	} else if manifest.mtimesCopyAddFilter != nil {
		mf := &filter.MergeableFilter{}
		mf.Merge(mtimesCopyFilter)
		mf.Merge(manifest.mtimesCopyAddFilter)
		mtimesCopyFilter = mf.ExportFilter()
	}
	g, err := newNamespaceTargetWithMounts(rootDir, nil)
	if err != nil {
		return nil, err
	}
	defer g.Quit()
	img, err := packImage(ctx, g, client, request, rootDir, manifest.filter,
		manifest.sourceImageInfo.treeCache, computedFilesList, imageFilter,
		owners, tgs, imageTriggers, mtimesCopyFilter, buildLog, logger)
	if err != nil {
		return nil, err
	}
	if gitInfo != nil {
		img.BuildBranch = gitInfo.branch
		img.BuildCommitId = gitInfo.commitId
		img.BuildGitUrl = gitInfo.gitUrl
	}
	img.SourceImage = manifest.sourceImageInfo.imageName
	return img, nil
}

func buildImageFromManifestAndUpload(ctx context.Context, client srpc.ClientI,
	options BuildLocalOptions, streamName string, expiresIn time.Duration,
	buildLog buildLogger, logger log.Logger) (*image.Image, string, error) {
	request := proto.BuildImageRequest{
		StreamName: streamName,
		ExpiresIn:  expiresIn,
	}
	img, err := buildImageFromManifest(
		ctx,
		client,
		options.ManifestDirectory,
		request,
		convertBindMounts(options.BindMounts),
		&imageStreamType{
			name: streamName,
			imageStreamConfigurationType: imageStreamConfigurationType{
				Variables: options.Variables,
			},
		},
		nil,
		options.MtimesCopyFilter,
		options.EnableDefaultInheritance,
		buildLog,
		logger)
	if err != nil {
		return nil, "", err
	}
	name, err := addImage(client, request, img)
	if err != nil {
		return nil, "", err
	}
	return img, name, nil
}

func buildTreeCache(rootDir string, fs *filesystem.FileSystem,
	buildLog io.Writer) (*treeCache, error) {
	cache := treeCache{
		inodeTable:  make(map[uint64]inodeData),
		pathToInode: make(map[string]uint64),
	}
	filenameToInodeTable := fs.FilenameToInodeTable()
	rootLength := len(rootDir)
	startTime := time.Now()
	err := filepath.Walk(rootDir,
		func(path string, info os.FileInfo, err error) error {
			if info.Mode()&os.ModeType != 0 {
				return nil
			}
			rootedPath := path[rootLength:]
			inum, ok := filenameToInodeTable[rootedPath]
			if !ok {
				return nil
			}
			gInode, ok := fs.InodeTable[inum]
			if !ok {
				return nil
			}
			rInode, ok := gInode.(*filesystem.RegularInode)
			if !ok {
				return nil
			}
			var stat syscall.Stat_t
			if err := syscall.Stat(path, &stat); err != nil {
				return err
			}
			cache.inodeTable[stat.Ino] = inodeData{
				ctime: stat.Ctim,
				hash:  rInode.Hash,
				size:  uint64(stat.Size),
			}
			cache.pathToInode[path] = uint64(stat.Ino)
			return nil
		})
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(buildLog, "Built tree cache in: %s\n",
		format.Duration(time.Since(startTime)))
	return &cache, nil
}

func buildTreeFromManifest(ctx context.Context, client srpc.ClientI,
	options BuildLocalOptions, buildLog io.Writer,
	logger log.Logger) (string, error) {
	rootDir, err := makeTempDirectory("", "tree")
	if err != nil {
		return "", err
	}
	_, err = unpackImageAndProcessManifest(ctx, client,
		options.ManifestDirectory, 0, rootDir,
		convertBindMounts(options.BindMounts), true,
		variablesGetter(options.Variables), buildLog, logger)
	if err != nil {
		os.RemoveAll(rootDir)
		return "", err
	}
	return rootDir, nil
}

func listComputedFiles(fs *filesystem.FileSystem) []util.ComputedFile {
	var computedFiles []util.ComputedFile
	fs.ForEachFile(
		func(path string, _ uint64, inode filesystem.GenericInode) error {
			if inode, ok := inode.(*filesystem.ComputedRegularInode); ok {
				computedFiles = append(computedFiles, util.ComputedFile{
					Filename: path,
					Source:   inode.Source,
				})
			}
			return nil
		})
	return computedFiles
}

func loadComputedFiles(manifestDir string) ([]util.ComputedFile, bool, error) {
	computedFiles, err := util.LoadComputedFiles(filepath.Join(manifestDir,
		"computed-files.json"))
	if os.IsNotExist(err) {
		computedFiles, err = util.LoadComputedFiles(
			filepath.Join(manifestDir, "computed-files"))
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, false, err
	}
	haveComputedFiles := err == nil
	addComputedFiles, err := util.LoadComputedFiles(
		filepath.Join(manifestDir, "computed-files.add.json"))
	if os.IsNotExist(err) {
		addComputedFiles, err = util.LoadComputedFiles(
			filepath.Join(manifestDir, "computed-files.add"))
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, false, err
	}
	haveAddComputedFiles := err == nil
	if !haveComputedFiles && !haveAddComputedFiles {
		return nil, false, nil
	} else if haveComputedFiles && haveAddComputedFiles {
		return nil, false, errors.New(
			"computed-files and computed-files.add files both present")
	} else if haveComputedFiles {
		// Return empty slice if empty file.
		if computedFiles == nil {
			computedFiles = []util.ComputedFile{}
		}
		return computedFiles, false, nil
	} else {
		return addComputedFiles, true, nil
	}
}

func loadOptionalFilter(filename string) (*filter.Filter, error) {
	f, err := filter.Load(filename)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if err := f.Compile(); err != nil {
		return nil, fmt.Errorf("error compiling %s: %s",
			filepath.Base(filename), err)
	}
	return f, nil
}

// loadFilter reads the filter, filter.add and filter.none files in manifestDir.
// A missing file is not an error. It returns:
//   - imageFilter: the filter from the filter or filter.add file. It is nil for
//     a sparse image or when neither file is present.
//   - isAdd: true if imageFilter came from filter.add, so it merges with the
//     SourceImage filter.
//   - isSparse: true if filter.none is present.
//   - err: set if more than one of the files is present, or if filter.none is
//     not empty. The other results are zero values in that case.
func loadFilter(manifestDir string) (
	imageFilter *filter.Filter, isAdd, isSparse bool, err error) {
	imageFilter, err = loadOptionalFilter(
		filepath.Join(manifestDir, "filter"))
	if err != nil {
		return nil, false, false, err
	}
	addFilter, err := loadOptionalFilter(
		filepath.Join(manifestDir, "filter.add"))
	if err != nil {
		return nil, false, false, err
	}
	sparseFilter, err := filter.Load(filepath.Join(manifestDir, "filter.none"))
	if err != nil && !os.IsNotExist(err) {
		return nil, false, false, err
	}
	if sparseFilter != nil && len(sparseFilter.FilterLines) > 0 {
		return nil, false, false, errors.New("filter.none file must be empty")
	}
	present := 0
	for _, f := range []*filter.Filter{imageFilter, addFilter, sparseFilter} {
		if f != nil {
			present++
		}
	}
	if present > 1 {
		return nil, false, false, errors.New(
			"only one of filter, filter.add and filter.none files may be present")
	}
	if sparseFilter != nil {
		return nil, false, true, nil
	} else if imageFilter != nil {
		return imageFilter, false, false, nil
	} else if addFilter != nil {
		return addFilter, true, false, nil
	} else {
		return nil, false, false, nil
	}
}

func loadOwners(manifestDir string) (OwnersType, error) {
	var owners OwnersType
	err := json.ReadFromFile(filepath.Join(manifestDir, "owners.json"), &owners)
	if err != nil {
		if os.IsNotExist(err) {
			return owners, nil
		}
		return OwnersType{}, err
	}
	return owners, nil
}

func loadTags(manifestDir string) (tags.Tags, error) {
	var tgs tags.Tags
	err := json.ReadFromFile(filepath.Join(manifestDir, "tags.json"), &tgs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if len(tgs) < 1 {
		return nil, nil
	}
	return tgs, nil
}

func loadTriggers(manifestDir string) (*triggers.Triggers, bool, error) {
	imageTriggers, err := triggers.Load(filepath.Join(manifestDir, "triggers"))
	if err != nil && !os.IsNotExist(err) {
		return nil, false, err
	}
	addTriggers, err := triggers.Load(filepath.Join(manifestDir,
		"triggers.add"))
	if err != nil && !os.IsNotExist(err) {
		return nil, false, err
	}
	if imageTriggers == nil && addTriggers == nil {
		return nil, false, nil
	} else if imageTriggers != nil && addTriggers != nil {
		return nil, false, errors.New(
			"triggers and triggers.add files both present")
	} else if imageTriggers != nil {
		return imageTriggers, false, nil
	} else {
		return addTriggers, true, nil
	}
}

func unpackImage(client srpc.ClientI, streamName, buildCommitId string,
	sourceImageTagsToMatch tags.MatchTags, maxSourceAge time.Duration,
	rootDir string, buildLog io.Writer, logger log.Logger) (
	*sourceImageInfoType, error) {
	ctimeResolution, err := getCtimeResolution()
	if err != nil {
		return nil, err
	}
	imageName, sourceImage, err := getLatestImage(client, streamName,
		buildCommitId, sourceImageTagsToMatch, buildLog, logger)
	if err != nil {
		return nil, err
	}
	var specifiedStream string
	if buildCommitId == "" {
		specifiedStream = streamName
	} else {
		specifiedStream = streamName + "@gitCommitId:" + buildCommitId
	}
	if len(sourceImageTagsToMatch) > 0 {
		specifiedStream += fmt.Sprintf("@tags:%v", sourceImageTagsToMatch)
	}
	if sourceImage == nil {
		return nil, &BuildErrorType{
			error:                  "no source image: " + specifiedStream,
			NeedSourceImage:        true,
			SourceImage:            streamName,
			SourceImageGitCommitId: buildCommitId,
		}
	}
	if maxSourceAge > 0 && time.Since(sourceImage.CreatedOn) > maxSourceAge {
		return nil, &BuildErrorType{
			error:                  "too old source image: " + specifiedStream,
			NeedSourceImage:        true,
			SourceImage:            streamName,
			SourceImageGitCommitId: buildCommitId,
		}
	}
	objClient := objectclient.AttachObjectClient(client)
	defer objClient.Close()
	err = util.Unpack(sourceImage.FileSystem, objClient, rootDir,
		stdlog.New(buildLog, "", 0))
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(buildLog, "Source image: %s\n", imageName)
	treeCache, err := buildTreeCache(rootDir, sourceImage.FileSystem, buildLog)
	if err != nil {
		return nil, err
	}
	time.Sleep(ctimeResolution)
	fmt.Fprintf(buildLog, "Waited %s (Ctime resolution)\n",
		format.Duration(ctimeResolution))
	return &sourceImageInfoType{
		computedFiles: listComputedFiles(sourceImage.FileSystem),
		filter:        sourceImage.Filter,
		imageName:     imageName,
		treeCache:     treeCache,
		triggers:      sourceImage.Triggers,
	}, nil
}

func urlToLocal(urlValue string) (string, error) {
	if parsedUrl, err := url.Parse(urlValue); err == nil {
		if parsedUrl.Scheme == "dir" {
			if parsedUrl.Path[0] != '/' {
				return "", fmt.Errorf("missing leading slash: %s",
					parsedUrl.Path)
			}
			return parsedUrl.Path, nil
		}
	}
	return "", nil
}
