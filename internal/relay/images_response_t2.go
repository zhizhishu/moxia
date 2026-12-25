package relay

import (
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
)

// proxyNonStreamT2 mirrors proxyNonStream/proxyNonStreamWithResponseID for the
// raw protocol callers owned by this lane, but uses usageScannerT2 so a
// response carrying multiple authoritative usage snapshots settles the latest/
// largest one instead of stopping at the first.
func proxyNonStreamT2(c *gin.Context, respUp *http.Response) (*imagesUsage, bool, error) {
	usage, written, _, err := proxyNonStreamWithResponseIDT2(c, respUp)
	return usage, written, err
}

func proxyNonStreamWithResponseIDT2(c *gin.Context, respUp *http.Response) (*imagesUsage, bool, string, error) {
	if identity, enabled := passthroughIdentityFor(c); enabled && identityJSONContentType(respUp.Header.Get("Content-Type")) {
		cached, err := prepareIdentityBody(respUp.Body, identity)
		if err != nil {
			return nil, false, "", err
		}
		defer cached.Close()
		reader, err := cached.NewReader()
		if err != nil {
			return nil, false, "", err
		}
		defer reader.Close()
		copyResponse := *respUp
		copyResponse.Body = reader
		respUp = &copyResponse
	}
	ct := respUp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/json"
	}
	c.Header("Content-Type", safeDownstreamContentType(ct))
	c.Status(respUp.StatusCode)

	scanner := newUsageScannerT2()
	idScanner := newResponsesIDScanner()

	buf := make([]byte, 32*1024)
	for {
		n, rerr := respUp.Body.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			scanner.Feed(chunk)
			idScanner.Feed(chunk)
			if _, werr := c.Writer.Write(chunk); werr != nil {
				return scanner.Usage(), true, idScanner.ID(), werr
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return scanner.Usage(), c.Writer.Written(), idScanner.ID(), rerr
		}
	}

	if delivery, ok := c.Writer.(*imagesDeliveryRecorder); ok && identityJSONContentType(ct) {
		captureImagesResponse(c, delivery.json.buf, scanner.Usage())
	}
	return scanner.Usage(), c.Writer.Written(), idScanner.ID(), nil
}
