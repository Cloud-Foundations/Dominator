package httpd

import (
	"bufio"
	"fmt"
	"net/http"
)

func (s state) listBuildLogHandler(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	writer := bufio.NewWriter(w)
	defer writer.Flush()
	imageName := req.URL.RawQuery
	image := s.imageDataBase.GetImage(imageName)
	if image == nil {
		fmt.Fprintf(writer, "Image: %s UNKNOWN!\n", imageName)
		return
	}
	if image.BuildLog == nil {
		fmt.Fprintf(writer, "No build log for image: %s\n", imageName)
		return
	}
	if image.BuildLog.Object == nil {
		fmt.Fprintf(writer, "No build log data for image: %s\n", imageName)
		return
	}
	fmt.Fprintf(writer, "Build log for image: %s\n\n", imageName)
	listObject(writer, s.objectServer, image.BuildLog.Object)
}
