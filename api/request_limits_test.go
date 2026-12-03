package api

import (
	"bytes"
	stdgzip "compress/gzip"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ginGzip "github.com/gin-contrib/gzip"
	"github.com/gin-gonic/gin"
)

func TestAPIRequestBodyLimitRejectsDeclaredOversize(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	called := false
	group := engine.Group("/api")
	group.Use(apiRequestBodyLimitWithLimit(4, "importdb"))
	group.POST("/:postAction", func(c *gin.Context) {
		called = true
		c.Status(http.StatusNoContent)
	})

	request := httptest.NewRequest(http.MethodPost, "/api/save", strings.NewReader("12345"))
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusRequestEntityTooLarge)
	}
	if called {
		t.Fatal("oversized request reached handler")
	}
}

func TestAPIRequestBodyLimitBoundsChunkedBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	var readErr error
	group := engine.Group("/api")
	group.Use(apiRequestBodyLimitWithLimit(4))
	group.POST("/:postAction", func(c *gin.Context) {
		_, readErr = io.ReadAll(c.Request.Body)
		c.Status(http.StatusNoContent)
	})

	request := httptest.NewRequest(http.MethodPost, "/api/save", strings.NewReader("12345"))
	request.ContentLength = -1
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNoContent)
	}
	if readErr == nil {
		t.Fatal("chunked request body was not bounded")
	}
	if _, ok := readErr.(*http.MaxBytesError); !ok {
		t.Fatalf("read error = %T (%v), want *http.MaxBytesError", readErr, readErr)
	}
}

func TestAPIRequestBodyLimitDoesNotInflateGzipBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	payload := bytes.Repeat([]byte("a"), 1<<20)
	var compressed bytes.Buffer
	writer := stdgzip.NewWriter(&compressed)
	if _, err := writer.Write(payload); err != nil {
		t.Fatalf("compress request fixture: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("finish request fixture: %v", err)
	}
	const limit = int64(4 << 10)
	if int64(compressed.Len()) >= limit {
		t.Fatalf("compressed fixture is %d bytes, want less than API limit %d", compressed.Len(), limit)
	}

	engine := gin.New()
	engine.Use(ginGzip.Gzip(ginGzip.DefaultCompression))
	var received []byte
	var readErr error
	group := engine.Group("/api")
	group.Use(apiRequestBodyLimitWithLimit(limit))
	group.POST("/save", func(c *gin.Context) {
		received, readErr = io.ReadAll(c.Request.Body)
		if readErr != nil {
			c.Status(http.StatusRequestEntityTooLarge)
			return
		}
		c.Status(http.StatusNoContent)
	})

	request := httptest.NewRequest(http.MethodPost, "/api/save", bytes.NewReader(compressed.Bytes()))
	request.Header.Set("Content-Encoding", "gzip")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNoContent)
	}
	if readErr != nil || !bytes.Equal(received, compressed.Bytes()) {
		t.Fatalf("gzip request was unexpectedly decoded or rejected: readErr=%v received=%d compressed=%d", readErr, len(received), compressed.Len())
	}
}

func TestAPIRequestBodyLimitDoesNotExposePartialForms(t *testing.T) {
	gin.SetMode(gin.TestMode)
	multipartData, multipartType := multipartForm(t)
	for _, tc := range []struct {
		name        string
		contentType string
		body        []byte
	}{
		{
			name:        "urlencoded",
			contentType: "application/x-www-form-urlencoded",
			body:        []byte("data=valid&padding=" + strings.Repeat("x", 600)),
		},
		{
			name:        "multipart",
			contentType: multipartType,
			body:        multipartData,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := gin.New()
			var parsed string
			group := engine.Group("/api")
			group.Use(apiRequestBodyLimitWithLimit(256))
			group.POST("/:postAction", func(c *gin.Context) {
				parsed = c.Request.FormValue("data")
				c.Status(http.StatusNoContent)
			})

			request := httptest.NewRequest(http.MethodPost, "/api/save", bytes.NewReader(tc.body))
			request.ContentLength = -1
			request.Header.Set("Content-Type", tc.contentType)
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNoContent)
			}
			if parsed != "" {
				t.Fatalf("oversized request exposed partial form data %q", parsed)
			}
		})
	}
}

func TestAPIRequestBodyLimitSkipsDedicatedUploadActions(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	called := false
	group := engine.Group("/api")
	group.Use(apiRequestBodyLimitWithLimit(4, "importdb", "validateBackup"))
	group.POST("/:postAction", func(c *gin.Context) {
		called = true
		c.Status(http.StatusNoContent)
	})

	for _, action := range []string{"importdb", "validateBackup"} {
		called = false
		request := httptest.NewRequest(http.MethodPost, "/api/"+action, strings.NewReader("12345"))
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusNoContent || !called {
			t.Errorf("%s: status=%d handlerCalled=%t", action, recorder.Code, called)
		}
	}
}

func TestAPIRequestLimiterBoundsSharedReadsAndWrites(t *testing.T) {
	gin.SetMode(gin.TestMode)
	limiter := newAPIRequestLimiter(2, 1)
	engine := gin.New()
	writeCalls := 0
	readCalls := 0
	api := engine.Group("/api")
	api.Use(limiter.middleware())
	api.POST("/write", func(c *gin.Context) {
		writeCalls++
		c.Status(http.StatusNoContent)
	})
	v2 := engine.Group("/apiv2")
	v2.Use(limiter.middleware())
	v2.POST("/write", func(c *gin.Context) {
		writeCalls++
		c.Status(http.StatusNoContent)
	})
	v2.GET("/read", func(c *gin.Context) {
		readCalls++
		c.Status(http.StatusNoContent)
	})

	releaseFirstWrite, ok := limiter.tryAcquire(http.MethodPost)
	if !ok {
		t.Fatal("failed to occupy a write slot")
	}

	writeRecorder := httptest.NewRecorder()
	engine.ServeHTTP(writeRecorder, httptest.NewRequest(http.MethodPost, "/apiv2/write", nil))
	if writeRecorder.Code != http.StatusServiceUnavailable || writeRecorder.Header().Get("Retry-After") != "1" {
		t.Fatalf("saturated cross-API write response: status=%d headers=%v", writeRecorder.Code, writeRecorder.Header())
	}
	if writeCalls != 0 {
		t.Fatalf("saturated write reached handler %d times", writeCalls)
	}

	readRecorder := httptest.NewRecorder()
	engine.ServeHTTP(readRecorder, httptest.NewRequest(http.MethodGet, "/apiv2/read", nil))
	if readRecorder.Code != http.StatusNoContent || readCalls != 1 {
		t.Fatalf("read should retain its separate capacity: status=%d calls=%d", readRecorder.Code, readCalls)
	}
	releaseFirstWrite()

	writeRecorder = httptest.NewRecorder()
	engine.ServeHTTP(writeRecorder, httptest.NewRequest(http.MethodPost, "/api/write", nil))
	if writeRecorder.Code != http.StatusNoContent || writeCalls != 1 {
		t.Fatalf("released write slot was not reusable: status=%d calls=%d", writeRecorder.Code, writeCalls)
	}
}

func TestAPIRequestLimiterPrecedesAuthenticationInBothRouteGroups(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	NewAPIHandler(engine.Group("/api"), nil)
	(&APIv2Handler{}).initRouter(engine.Group("/apiv2"))

	releases := make([]func(), 0, maxConcurrentAPIRequests)
	for i := 0; i < maxConcurrentAPIRequests; i++ {
		release, ok := sharedAPIRequestLimiter.tryAcquire(http.MethodGet)
		if !ok {
			for _, release := range releases {
				release()
			}
			t.Fatalf("occupied only %d of %d shared request slots", i, maxConcurrentAPIRequests)
		}
		releases = append(releases, release)
	}
	defer func() {
		for _, release := range releases {
			release()
		}
	}()

	for _, path := range []string{"/api/status", "/apiv2/status"} {
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" {
			t.Errorf("%s: saturated request passed a pre-limiter middleware: status=%d headers=%v", path, recorder.Code, recorder.Header())
		}
	}
}

func TestAPIRequestLimiterBoundsTotalRequestsAndReleasesOnAbort(t *testing.T) {
	gin.SetMode(gin.TestMode)
	limiter := newAPIRequestLimiter(1, 1)
	engine := gin.New()
	group := engine.Group("/api")
	group.Use(limiter.middleware())
	group.GET("/read", func(c *gin.Context) {
		c.AbortWithStatus(http.StatusNoContent)
	})

	releaseRead, ok := limiter.tryAcquire(http.MethodGet)
	if !ok {
		t.Fatal("failed to occupy the total request slot")
	}
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/read", nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("saturated request status = %d, want %d", recorder.Code, http.StatusServiceUnavailable)
	}
	releaseRead()

	recorder = httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/read", nil))
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("aborted handler leaked a slot: status=%d", recorder.Code)
	}
}

func TestAPIRequestLimiterAppliesWriteLimitToMutatingMethods(t *testing.T) {
	limiter := newAPIRequestLimiter(8, 1)
	release, ok := limiter.tryAcquire(http.MethodPost)
	if !ok {
		t.Fatal("failed to occupy the write slot")
	}
	defer release()

	for _, method := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if _, ok := limiter.tryAcquire(method); ok {
			t.Errorf("%s acquired a slot while the write limit was saturated", method)
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		readRelease, ok := limiter.tryAcquire(method)
		if !ok {
			t.Errorf("%s was incorrectly charged against the write limit", method)
			continue
		}
		readRelease()
	}
}

func multipartForm(t *testing.T) ([]byte, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("data", "valid"); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteField("padding", strings.Repeat("x", 600)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes(), writer.FormDataContentType()
}
