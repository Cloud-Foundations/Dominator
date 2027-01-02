package httpd

import (
	"bufio"
	"fmt"
	"net/http"
)

func (s state) listReleaseNotesHandler(w http.ResponseWriter,
	req *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	writer := bufio.NewWriter(w)
	defer writer.Flush()
	imageName := req.URL.RawQuery
	image := s.imageDataBase.GetImage(imageName)
	if image == nil {
		fmt.Fprintf(writer, "Image: %s UNKNOWN!\n", imageName)
		return
	}
	if image.ReleaseNotes == nil {
		fmt.Fprintf(writer, "No release notes for image: %s\n", imageName)
		return
	}
	if image.ReleaseNotes.Object == nil {
		fmt.Fprintf(writer, "No release notes data for image: %s\n", imageName)
		return
	}
	fmt.Fprintf(writer, "Release notes for image: %s\n\n", imageName)
	listObject(writer, s.objectServer, image.ReleaseNotes.Object)
}
