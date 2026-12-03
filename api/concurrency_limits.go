package api

import (
	"net/http"
	"sync"

	"github.com/gin-gonic/gin"
)

const (
	maxConcurrentAPIRequests = 32
	maxConcurrentAPIWrites   = 4
)

type apiRequestLimiter struct {
	requests chan struct{}
	writes   chan struct{}
}

func newAPIRequestLimiter(requestLimit, writeLimit int) *apiRequestLimiter {
	if requestLimit < 1 || writeLimit < 1 || writeLimit > requestLimit {
		panic("API request limits must be positive and writes cannot exceed total requests")
	}
	return &apiRequestLimiter{
		requests: make(chan struct{}, requestLimit),
		writes:   make(chan struct{}, writeLimit),
	}
}

func (l *apiRequestLimiter) middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		release, ok := l.tryAcquire(c.Request.Method)
		if !ok {
			c.Header("Retry-After", "1")
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, Msg{
				Success: false,
				Msg:     "API temporarily busy; retry shortly",
			})
			return
		}
		defer release()
		c.Next()
	}
}

func (l *apiRequestLimiter) tryAcquire(method string) (func(), bool) {
	select {
	case l.requests <- struct{}{}:
	default:
		return nil, false
	}

	isWrite := isAPIWriteMethod(method)
	if isWrite {
		select {
		case l.writes <- struct{}{}:
		default:
			<-l.requests
			return nil, false
		}
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			if isWrite {
				<-l.writes
			}
			<-l.requests
		})
	}, true
}

func isAPIWriteMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	default:
		return true
	}
}

var sharedAPIRequestLimiter = newAPIRequestLimiter(maxConcurrentAPIRequests, maxConcurrentAPIWrites)

func apiRequestConcurrencyLimit() gin.HandlerFunc {
	return sharedAPIRequestLimiter.middleware()
}
