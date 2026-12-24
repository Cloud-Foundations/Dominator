package scanner

import (
	"os"
	"path"
	"time"

	"github.com/Cloud-Foundations/Dominator/lib/image"
)

func imageIsExpired(img *image.Image) bool {
	if !img.ExpiresAt.IsZero() && img.ExpiresAt.Sub(time.Now()) <= 0 {
		return true
	}
	return false
}

// This will grab and release the lock.
func (imdb *ImageDataBase) expireImage(img *imageType, name string) {
	imdb.Lock()
	haveLock := true
	defer func() {
		if haveLock {
			imdb.Unlock()
		}
	}()
	if img.image.ExpiresAt.IsZero() {
		return
	}
	duration := img.image.ExpiresAt.Sub(time.Now())
	if duration > 0 {
		time.AfterFunc(duration, func() { imdb.expireImage(img, name) })
		return
	}
	if img.deleting {
		imdb.Logger.Printf("Cannot expire already deleting image: %s\n", name)
		return
	}
	if img.modifying {
		time.AfterFunc(time.Second, func() { imdb.expireImage(img, name) })
		return
	}
	img.deleting = true
	imdb.Unlock()
	haveLock = false
	imdb.Logger.Printf("Auto expiring (deleting) image: %s\n", name)
	pathname := path.Join(imdb.BaseDirectory, name)
	if err := os.Remove(pathname); err != nil {
		imdb.Logger.Println(err) // On reload it should get cleaned up.
	}
	imdb.Lock()
	haveLock = true
	imdb.deleteImageAndUpdateUnreferencedObjectsList(name)
}

// This will grab and release the lock.
func (imdb *ImageDataBase) scheduleExpiration(img *imageType, name string) {
	imdb.RLock()
	defer imdb.RUnlock()
	if img.deleting {
		return
	}
	if img.image.ExpiresAt.IsZero() {
		return
	}
	duration := img.image.ExpiresAt.Sub(time.Now())
	if duration <= 0 {
		return
	}
	time.AfterFunc(duration, func() { imdb.expireImage(img, name) })
	return
}
