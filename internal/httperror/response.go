// Package httperror writes pre-stream JSON errors for downstream HTTP clients.
package httperror

import "github.com/gin-gonic/gin"

type errorResponse struct {
	Code      int    `json:"code"`
	ErrorCode string `json:"error_code,omitempty"`
	Message   string `json:"message"`
}

// Error aborts with a native error response without an error code.
func Error(c *gin.Context, code int, err string) {
	ErrorWithCode(c, code, "", err)
}

// OpenAIError aborts with an OpenAI error envelope, including an empty code.
func OpenAIError(c *gin.Context, code int, errType string, errCode string, message string) {
	if errType == "" {
		errType = "invalid_request_error"
	}
	c.AbortWithStatusJSON(code, gin.H{
		"error": gin.H{
			"message": message,
			"type":    errType,
			"code":    errCode,
		},
	})
}

// ErrorWithCode aborts with a native error response and optional error code.
func ErrorWithCode(c *gin.Context, code int, errorCode string, err string) {
	c.AbortWithStatusJSON(code, errorResponse{
		Code:      code,
		ErrorCode: errorCode,
		Message:   err,
	})
}
