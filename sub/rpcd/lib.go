package rpcd

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/Cloud-Foundations/Dominator/lib/constants"
	"github.com/Cloud-Foundations/Dominator/lib/fsutil"
	"github.com/Cloud-Foundations/Dominator/lib/srpc"
)

const (
	maximumClientLockDuration = 15 * time.Second
)

func readStringFromFile(filename string) string {
	if filename == "" {
		return ""
	}
	if file, err := os.Open(filename); err != nil {
		return ""
	} else {
		defer file.Close()
		var value string
		num, err := fmt.Fscanf(file, "%s", &value)
		if err == nil && num == 1 {
			return value
		}
		return ""
	}
}

func readInitialImageFile() string {
	return readStringFromFile(constants.InitialImageNameFile)
}

func readPatchedImageFile() string {
	return readStringFromFile(constants.PatchedImageNameFile)
}

func writeStringToFile(filename, value string) error {
	if filename == "" {
		return nil
	}
	writer, err := fsutil.CreateRenamingWriter(filename, fsutil.PublicFilePerms)
	if err != nil {
		return err
	}
	fmt.Fprintln(writer, value)
	return writer.Close()
}

// Check if another client has the client lock. The object lock must be
// held. Returns an error if another client has the lock.
func (t *rpcType) checkIfLockedByAnotherClient(conn *srpc.Conn) error {
	if t.lockedBy == nil {
		if !t.lockedUntil.IsZero() {
			t.lockedUntil = time.Time{}
		}
		return nil
	}
	if time.Since(t.lockedUntil) >= 0 {
		t.lockedBy = nil
		t.lockedUntil = time.Time{}
		return nil
	}
	if t.lockedBy == conn {
		return nil
	}
	return errors.New("another client has the lock")
}

// Try to grab the client lock. The object lock must be held. If duration is
// zero or less, only a check is performed.
// Returns an error if another client has the lock.
func (t *rpcType) getClientLock(conn *srpc.Conn, duration time.Duration) error {
	if err := t.checkIfLockedByAnotherClient(conn); err != nil {
		return err
	}
	if duration <= 0 {
		return nil
	}
	t.lockedBy = conn
	if duration > maximumClientLockDuration {
		duration = maximumClientLockDuration
	}
	t.lockedUntil = time.Now().Add(duration)
	return nil
}
