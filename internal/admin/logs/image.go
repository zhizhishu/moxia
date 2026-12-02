package logs

import (
	"errors"
	"os"

	"github.com/zhizhishu/octopus/internal/logimage"
)

var ErrInvalidImageHash = errors.New("invalid image hash")
var ErrImageNotFound = errors.New("image not found")

// OpenImage validates before filesystem lookup. The HTTP caller owns the opened
// file's lifetime, regular-file check and serving response.
func OpenImage(hash string) (*os.File, string, error) {
	// 先校验再拼路径：只有 64 位小写十六进制能走到文件系统，../ 之类根本进不来。
	if !logimage.ValidHash(hash) {
		return nil, "", ErrInvalidImageHash
	}
	path, ext, ok := logimage.Find(hash)
	if !ok {
		return nil, "", ErrImageNotFound
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, "", ErrImageNotFound
	}
	return f, ext, nil
}
