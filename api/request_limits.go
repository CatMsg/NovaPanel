package api

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

const maxAPIRequestBodyBytes int64 = 32 << 20

func apiRequestBodyLimit(skipActions ...string) gin.HandlerFunc {
	return apiRequestBodyLimitWithLimit(maxAPIRequestBodyBytes, skipActions...)
}

func apiRequestBodyLimitWithLimit(limit int64, skipActions ...string) gin.HandlerFunc {
	skip := make(map[string]struct{}, len(skipActions))
	for _, action := range skipActions {
		skip[action] = struct{}{}
	}
	return func(c *gin.Context) {
		if c.Request.Method != http.MethodPost {
			c.Next()
			return
		}
		if _, ok := skip[c.Param("postAction")]; ok {
			c.Next()
			return
		}
		if c.Request.ContentLength > limit {
			c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, Msg{Success: false, Msg: "request body exceeds the API limit"})
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		c.Next()
	}
}
