package handlers

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	adminlogs "github.com/zhizhishu/moxia/internal/admin/logs"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/server/resp"
)

// Candidate-list bounds for the model picker. Too small hides models the operator
// knows exist; too large turns a dropdown into a scroll dungeon.
const (
	logModelFacetDefaultLimit = 50
	logModelFacetMaxLimit     = 200
)

// logModelFacetLimit reads ?limit= for the candidate list.
//
// Same stance as listLog's page/page_size: unparsable text is a harmless typo in a
// URL, not a client error, so it falls back to the default instead of 400-ing the
// picker. Out-of-range values are clamped, never rejected.
func logModelFacetLimit(c *gin.Context) int {
	limit, err := strconv.Atoi(strings.TrimSpace(c.Query("limit")))
	if err != nil {
		return logModelFacetDefaultLimit
	}
	if limit < 1 {
		return 1
	}
	if limit > logModelFacetMaxLimit {
		return logModelFacetMaxLimit
	}
	return limit
}

// listLogModelFacets returns the model candidates (with counts) that really exist
// under the caller's current log filter, so the log page can offer a model picker
// instead of a free-text field that guesses.
//
// It owns no query logic: time range, filter params, the admin-only scope params and
// the role split are the exact helpers listLog/countLog use, and the aggregation is a
// thin forward to adminlogs.ModelFacets. A picker must never be able to see more than
// the list it filters, so the two paths share one scope construction rather than
// growing a second, subtly wider one.
func listLogModelFacets(c *gin.Context) {
	startTime, endTime, err := parseLogTimeRange(c)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}

	scope := logScopeFromContext(c)
	scope = parseLogFilterParams(c, scope)
	isAdmin := middleware.CurrentUserIsAdmin(c)
	if isAdmin {
		scope, err = logScopeFromAdminQuery(c, scope)
		if err != nil {
			resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
			return
		}
	} else {
		// Same defense in depth as listLog: a non-admin is already narrowed to their
		// own rows, but keep the scope redacted too so no IP/content/attempts can ride
		// along if a later step ever bypasses the projection.
		scope.Redact = true
	}

	// The candidate list must not filter itself: ?model= narrows the log rows, and if
	// it stayed in the scope the picker would only ever offer the model already
	// selected — i.e. every other model would disappear exactly when you want to
	// switch to it.
	scope.Model = ""

	scope.Severity = severityFromQuery(c)
	scope.RetriedOnly = retriedFromQuery(c)
	scope.HideModelTest = hideModelTestFromQuery(c)
	scope.UpstreamModelMismatch = upstreamModelMismatchFromQuery(c)
	scope.Search = strings.TrimSpace(c.Query("search"))

	// ?q= narrows the candidate names only; it must not become the row filter (that is
	// ?search=), so it is passed separately and never written into scope.
	result, err := adminlogs.ModelFacets(c.Request.Context(), startTime, endTime, &scope, strings.TrimSpace(c.Query("q")), logModelFacetLimit(c), isAdmin)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}

	resp.Success(c, result)
}
