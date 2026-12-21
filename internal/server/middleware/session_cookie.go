package middleware

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const SessionCookieName = "moxia_session"
const SessionCookiePath = "/api"

// SetSessionCookie scopes the browser credential to management API requests.
func SetSessionCookie(c *gin.Context, token string, expireAtRFC3339 string) {
	maxAge := 900
	if exp, err := time.Parse(time.RFC3339, expireAtRFC3339); err == nil {
		if seconds := int(time.Until(exp).Seconds()); seconds > 0 {
			maxAge = seconds
		}
	}
	http.SetCookie(c.Writer, &http.Cookie{
		Name: SessionCookieName, Value: token, Path: SessionCookiePath,
		MaxAge: maxAge, HttpOnly: true, Secure: IsHTTPSRequest(c), SameSite: http.SameSiteLaxMode,
	})
}

func ClearSessionCookie(c *gin.Context) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name: SessionCookieName, Value: "", Path: SessionCookiePath,
		MaxAge: -1, Expires: time.Unix(0, 0).UTC(),
		HttpOnly: true, Secure: IsHTTPSRequest(c), SameSite: http.SameSiteLaxMode,
	})
}

func ReadSessionCookie(c *gin.Context) string {
	token, err := c.Cookie(SessionCookieName)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(token)
}
