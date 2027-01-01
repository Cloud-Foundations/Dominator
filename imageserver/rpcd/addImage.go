package rpcd

import (
	"errors"
	"time"

	iclient "github.com/Cloud-Foundations/Dominator/imageserver/client"
	"github.com/Cloud-Foundations/Dominator/lib/srpc"
	"github.com/Cloud-Foundations/Dominator/proto/imageserver"
)

func (t *srpcType) AddImage(conn *srpc.Conn,
	request imageserver.AddImageRequest,
	reply *imageserver.AddImageResponse) error {
	err := t.imageDataBase.CheckAddAllowed(request.Image, request.ImageName,
		conn.GetAuthInformation())
	if err != nil {
		return err
	}
	request.Image.CreatedBy = conn.Username() // Must always set this field.
	request.Image.CreatedOn = time.Now()      // Must always set this field.
	return t.AddImageTrusted(conn, request, reply)
}

func (t *srpcType) AddImageTrusted(conn *srpc.Conn,
	request imageserver.AddImageRequest,
	reply *imageserver.AddImageResponse) error {
	if request.Image == nil {
		return errors.New("nil image")
	}
	if t.imageDataBase.CheckImage(request.ImageName) {
		return errors.New("image already exists")
	}
	if request.Image.FileSystem == nil {
		return errors.New("nil file-system")
	}
	err := request.Image.VerifyObjects(t.imageDataBase.ObjectServer())
	if err != nil {
		return err
	}
	t.setImageInjectionState(request.ImageName, true)
	defer t.setImageInjectionState(request.ImageName, false)
	if err := t.injectImage(conn, request); err != nil {
		return err
	}
	if err := request.Image.FileSystem.RebuildInodePointers(); err != nil {
		return err
	}
	username := request.Image.CreatedBy
	if username == "" {
		t.logger.Printf("AddImage(%s)\n", request.ImageName)
	} else {
		t.logger.Printf("AddImage(%s) by %s\n", request.ImageName, username)
	}
	return t.imageDataBase.AddImage(request.Image, request.ImageName,
		conn.GetAuthInformation())
}

func (t *srpcType) injectImage(conn *srpc.Conn,
	request imageserver.AddImageRequest) error {
	if t.replicationMaster == "" {
		return nil
	}
	masterClient, err := srpc.DialHTTP("tcp", t.replicationMaster, 0)
	if err != nil {
		return err
	}
	defer masterClient.Close()
	return iclient.AddImageTrusted(masterClient, request.ImageName,
		request.Image)
}

func (t *srpcType) setImageInjectionState(name string, injecting bool) {
	t.imagesBeingInjectedLock.Lock()
	defer t.imagesBeingInjectedLock.Unlock()
	if injecting {
		t.imagesBeingInjected[name] = struct{}{}
	} else {
		defer delete(t.imagesBeingInjected, name)
	}
}
