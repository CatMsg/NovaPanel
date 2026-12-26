package web

import (
	"context"
	"crypto/tls"
	"embed"
	"html/template"
	"io"
	"io/fs"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/CatMsg/NovaPanel/api"
	"github.com/CatMsg/NovaPanel/config"
	"github.com/CatMsg/NovaPanel/logger"
	"github.com/CatMsg/NovaPanel/middleware"
	"github.com/CatMsg/NovaPanel/network"
	"github.com/CatMsg/NovaPanel/security"
	"github.com/CatMsg/NovaPanel/service"

	"github.com/gin-contrib/gzip"
	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
)

//go:embed *
var content embed.FS

type Server struct {
	httpServer     *http.Server
	listener       net.Listener
	ctx            context.Context
	cancel         context.CancelFunc
	settingService service.SettingService
}

func NewServer() *Server {
	ctx, cancel := context.WithCancel(context.Background())
	return &Server{
		ctx:    ctx,
		cancel: cancel,
	}
}

func (s *Server) initRouter() (*gin.Engine, error) {
	if config.IsDebug() {
		gin.SetMode(gin.DebugMode)
	} else {
		gin.DefaultWriter = io.Discard
		gin.DefaultErrorWriter = io.Discard
		gin.SetMode(gin.ReleaseMode)
	}

	engine := gin.Default()
	engine.Use(middleware.SecurityHeaders())

	// Load the HTML template
	t := template.New("").Funcs(engine.FuncMap)
	template, err := t.ParseFS(content, "html/index.html")
	if err != nil {
		return nil, err
	}
	engine.SetHTMLTemplate(template)

	base_url, err := s.settingService.GetWebPath()
	if err != nil {
		return nil, err
	}

	webDomain, err := s.settingService.GetWebDomain()
	if err != nil {
		return nil, err
	}

	if webDomain != "" {
		engine.Use(middleware.DomainValidator(webDomain))
	}

	secret, err := s.settingService.GetSecret()
	if err != nil {
		return nil, err
	}

	engine.Use(api.LoginRequestBodyDeadlineMiddleware())
	engine.Use(gzip.Gzip(gzip.DefaultCompression))
	assetsBasePath := base_url + "assets/"

	store := cookie.NewStore(secret)
	engine.Use(sessions.Sessions(api.SessionCookieName, store))

	engine.Use(func(c *gin.Context) {
		uri := c.Request.RequestURI
		if strings.HasPrefix(uri, assetsBasePath) {
			c.Header("Cache-Control", "max-age=31536000")
		}
	})

	// Serve the assets folder
	assetsFS, err := fs.Sub(content, "html/assets")
	if err != nil {
		return nil, err
	}

	engine.StaticFS(assetsBasePath, http.FS(assetsFS))

	// PWA entry files live beside index.html and must respect a custom panel path.
	// Keep them out of the immutable asset cache so upgrades take effect promptly.
	for _, name := range []string{"manifest.webmanifest", "service-worker.js"} {
		assetName := name
		engine.GET(base_url+assetName, func(c *gin.Context) {
			data, readErr := content.ReadFile("html/" + assetName)
			if readErr != nil {
				c.String(http.StatusNotFound, "")
				return
			}
			c.Header("Cache-Control", "no-cache, no-store, must-revalidate")
			switch assetName {
			case "manifest.webmanifest":
				c.Data(http.StatusOK, "application/manifest+json", data)
			default:
				c.Data(http.StatusOK, "text/javascript; charset=utf-8", data)
			}
		})
	}

	group_apiv2 := engine.Group(base_url + "apiv2")
	apiv2 := api.NewAPIv2Handler(group_apiv2)

	group_api := engine.Group(base_url + "api")
	api.NewAPIHandler(group_api, apiv2)

	// Serve index.html as the entry point
	// Handle all other routes by serving index.html
	engine.NoRoute(func(c *gin.Context) {
		requestPath := c.Request.URL.Path
		if requestPath == strings.TrimSuffix(base_url, "/") {
			if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
				c.Header("Allow", "GET, HEAD")
				c.AbortWithStatus(http.StatusMethodNotAllowed)
				return
			}
			c.Redirect(http.StatusTemporaryRedirect, base_url)
			return
		}
		if !strings.HasPrefix(requestPath, base_url) {
			c.String(404, "")
			return
		}
		relativePath := strings.TrimPrefix(requestPath, base_url)
		if relativePath == "api" || strings.HasPrefix(relativePath, "api/") ||
			relativePath == "apiv2" || strings.HasPrefix(relativePath, "apiv2/") {
			c.String(http.StatusNotFound, "")
			return
		}
		if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
			c.Header("Allow", "GET, HEAD")
			c.AbortWithStatus(http.StatusMethodNotAllowed)
			return
		}
		active, err := api.SessionActive(c)
		if err != nil {
			c.String(http.StatusServiceUnavailable, "unable to validate login session")
			return
		}
		if requestPath != base_url+"login" && !active {
			c.Redirect(http.StatusTemporaryRedirect, base_url+"login")
			return
		}
		if requestPath == base_url+"login" && active {
			c.Redirect(http.StatusTemporaryRedirect, base_url)
			return
		}
		nonce, err := security.NewCSPNonce()
		if err != nil {
			logger.Error("unable to generate page CSP nonce: ", err)
			c.String(http.StatusInternalServerError, "unable to prepare page")
			return
		}
		c.Header("Content-Security-Policy", "default-src 'self'; script-src 'self' 'nonce-"+nonce+"'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; worker-src 'self' blob:; manifest-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'")
		c.HTML(http.StatusOK, "index.html", gin.H{"BASE_URL": base_url, "ScriptNonce": nonce})
	})

	return engine, nil
}

func (s *Server) Start() (err error) {
	//This is an anonymous function, no function name
	defer func() {
		if err != nil {
			_ = s.Stop()
		}
	}()

	engine, err := s.initRouter()
	if err != nil {
		return err
	}

	certFile, err := s.settingService.GetCertFile()
	if err != nil {
		return err
	}
	keyFile, err := s.settingService.GetKeyFile()
	if err != nil {
		return err
	}
	listen, err := s.settingService.GetListen()
	if err != nil {
		return err
	}
	port, err := s.settingService.GetPort()
	if err != nil {
		return err
	}
	listenAddr := net.JoinHostPort(listen, strconv.Itoa(port))
	listener, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return err
	}
	if certFile != "" || keyFile != "" {
		cert, err := service.LoadTLSKeyPair(certFile, keyFile)
		if err != nil {
			_ = listener.Close()
			return err
		}
		c := network.NewServerTLSConfig(cert)
		webDomain, err := s.settingService.GetWebDomain()
		if err != nil {
			_ = listener.Close()
			return err
		}
		redirectHosts := []string{webDomain}
		if webDomain == "" {
			redirectHosts = network.TLSCertificateHosts(cert)
		}
		listener = network.NewAutoHttpsListener(listener, redirectHosts...)
		listener = tls.NewListener(listener, c)
	}

	if certFile != "" || keyFile != "" {
		logger.Info("web server run https on", listener.Addr())
	} else {
		logger.Info("web server run http on", listener.Addr())
	}
	s.listener = listener

	httpServer := network.NewHTTPServer(engine)
	s.httpServer = httpServer

	go func() {
		if serveErr := httpServer.Serve(listener); serveErr != nil && serveErr != http.ErrServerClosed {
			logger.Warning("web server stopped unexpectedly:", serveErr)
		}
	}()

	return nil
}

func (s *Server) Stop() error {
	var err error
	if s.httpServer != nil {
		shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 30*time.Second)
		err = s.httpServer.Shutdown(shutdownCtx)
		cancelShutdown()
		// Shutdown only closes listeners already registered by Serve.
		// An immediate restart may run before the Serve goroutine starts.
		if s.listener != nil {
			_ = s.listener.Close()
		}
		if err != nil {
			s.cancel()
			return err
		}
	} else if s.listener != nil {
		err = s.listener.Close()
		if err != nil {
			s.cancel()
			return err
		}
	}
	s.cancel()
	return nil
}

func (s *Server) Restart() error {
	if err := s.Stop(); err != nil {
		return err
	}
	return s.Start()
}

func (s *Server) GetCtx() context.Context {
	return s.ctx
}
