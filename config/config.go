package config

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

//go:embed version
var version string

//go:embed name
var name string

type LogLevel string

const (
	Debug LogLevel = "debug"
	Info  LogLevel = "info"
	Warn  LogLevel = "warn"
	Error LogLevel = "error"
)

func GetVersion() string {
	return strings.TrimSpace(version)
}

func GetName() string {
	return strings.TrimSpace(name)
}

func GetLogLevel() LogLevel {
	if IsDebug() {
		return Debug
	}
	logLevel := RuntimeEnv("LOG_LEVEL")
	if logLevel == "" {
		return Info
	}
	return LogLevel(logLevel)
}

func IsDebug() bool {
	return RuntimeEnv("DEBUG") == "true"
}

// IsDevelopmentMode identifies the local run mode that enables the development
// default administrator and loopback-only panel listeners.
func IsDevelopmentMode() bool {
	return RuntimeEnv("DEVELOPMENT_DEFAULT_ADMIN") == "1"
}

// IsDevelopmentSafeMode keeps imported production data from opening listeners
// or triggering host/remote side effects during ordinary local UI development.
// A developer must explicitly opt in before enabling the data plane.
func IsDevelopmentSafeMode() bool {
	return IsDevelopmentMode() && RuntimeEnv("DEVELOPMENT_ENABLE_DATA_PLANE") != "1"
}

func RuntimeEnv(suffix string) string {
	return os.Getenv("NOVAS_" + suffix)
}

func GetDBFolderPath() string {
	dbFolderPath := RuntimeEnv("DB_FOLDER")
	if dbFolderPath == "" {
		dir, err := filepath.Abs(filepath.Dir(os.Args[0]))
		if err != nil {
			return "/usr/local/novas/db"
		}
		dbFolderPath = filepath.Join(dir, "db")
	}
	return dbFolderPath
}

func GetDBPath() string {
	return fmt.Sprintf("%s/%s.db", GetDBFolderPath(), GetName())
}
