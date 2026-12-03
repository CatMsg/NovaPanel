package logger

import (
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/op/go-logging"
)

const (
	logBufferMaxEntries = 10240
	logBufferMaxBytes   = 4 << 20
	maxLogMessageBytes  = 4 << 10
	truncatedLogSuffix  = " ... [truncated]"
)

type bufferedLog struct {
	time  string
	level logging.Level
	log   string
}

var (
	// CLI commands can use service code before the application configures its
	// final backend. Keep the package logger valid during that bootstrap phase.
	logger         atomic.Pointer[logging.Logger]
	logBuffer      = make([]bufferedLog, logBufferMaxEntries)
	logBufferStart int
	logBufferCount int
	logBufferBytes int
	logBufferMu    sync.RWMutex
)

func init() {
	logger.Store(logging.MustGetLogger("novas"))
}

func InitLogger(level logging.Level) {
	newLogger := logging.MustGetLogger("novas")
	var err error
	var backend logging.Backend
	var format logging.Formatter

	_, inContainer := os.LookupEnv("container")
	if !inContainer {
		if _, statErr := os.Stat("/.dockerenv"); statErr == nil {
			inContainer = true
		}
	}
	if inContainer {
		backend = logging.NewLogBackend(os.Stderr, "", 0)
		format = logging.MustStringFormatter(`%{time:2006/01/02 15:04:05} %{level} - %{message}`)
	} else {
		backend, err = logging.NewSyslogBackend("")
		if err != nil {
			fmt.Println("Unable to use syslog: " + err.Error())
			backend = logging.NewLogBackend(os.Stderr, "", 0)
		}
		if err != nil {
			format = logging.MustStringFormatter(`%{time:2006/01/02 15:04:05} %{level} - %{message}`)
		} else {
			format = logging.MustStringFormatter(`%{level} - %{message}`)
		}
	}

	backendFormatter := logging.NewBackendFormatter(backend, format)
	backendLeveled := logging.AddModuleLevel(backendFormatter)
	backendLeveled.SetLevel(level, "novas")
	newLogger.SetBackend(backendLeveled)

	logger.Store(newLogger)
}

func GetLogger() *logging.Logger {
	return logger.Load()
}

func Debug(args ...interface{}) {
	emit("DEBUG", fmt.Sprint(args...))
}

func Debugf(format string, args ...interface{}) {
	emit("DEBUG", fmt.Sprintf(format, args...))
}

func Info(args ...interface{}) {
	emit("INFO", fmt.Sprint(args...))
}

func Infof(format string, args ...interface{}) {
	emit("INFO", fmt.Sprintf(format, args...))
}

func Warning(args ...interface{}) {
	emit("WARNING", fmt.Sprint(args...))
}

func Warningf(format string, args ...interface{}) {
	emit("WARNING", fmt.Sprintf(format, args...))
}

// AuditWarningf writes security events directly to stderr so systemd-journald
// reliably associates them with novas.service for Fail2ban matching.
func AuditWarningf(format string, args ...interface{}) {
	message := truncateLogMessage(fmt.Sprintf(format, args...))
	fmt.Fprintln(os.Stderr, "WARNING - "+message)
	addToBuffer("WARNING", message)
}

func Error(args ...interface{}) {
	emit("ERROR", fmt.Sprint(args...))
}

func Errorf(format string, args ...interface{}) {
	emit("ERROR", fmt.Sprintf(format, args...))
}

func emit(level, message string) {
	message = truncateLogMessage(message)
	activeLogger := GetLogger()
	switch level {
	case "DEBUG":
		activeLogger.Debug(message)
	case "INFO":
		activeLogger.Info(message)
	case "WARNING":
		activeLogger.Warning(message)
	case "ERROR":
		activeLogger.Error(message)
	}
	addToBuffer(level, message)
}

func truncateLogMessage(message string) string {
	if len(message) <= maxLogMessageBytes {
		return message
	}
	end := maxLogMessageBytes - len(truncatedLogSuffix)
	for end > 0 && !utf8.RuneStart(message[end]) {
		end--
	}
	return message[:end] + truncatedLogSuffix
}

func addToBuffer(level, newLog string) {
	newLog = truncateLogMessage(newLog)
	logBufferMu.Lock()
	defer logBufferMu.Unlock()

	logLevel, _ := logging.LogLevel(level)
	t := time.Now()
	if logBufferCount == logBufferMaxEntries {
		evictOldestLog()
	}

	index := (logBufferStart + logBufferCount) % logBufferMaxEntries
	logBuffer[index] = bufferedLog{
		time:  t.Format("2006/01/02 15:04:05"),
		level: logLevel,
		log:   newLog,
	}
	logBufferCount++
	logBufferBytes += len(newLog)
	for logBufferBytes > logBufferMaxBytes && logBufferCount > 0 {
		evictOldestLog()
	}
}

func evictOldestLog() {
	logBufferBytes -= len(logBuffer[logBufferStart].log)
	logBuffer[logBufferStart] = bufferedLog{}
	logBufferStart = (logBufferStart + 1) % logBufferMaxEntries
	logBufferCount--
}

func GetLogs(c int, level string) []string {
	if c < 1 {
		c = 10
	} else if c > 1000 {
		c = 1000
	}
	logBufferMu.RLock()
	defer logBufferMu.RUnlock()

	var output []string
	logLevel, _ := logging.LogLevel(level)

	for i := logBufferCount - 1; i >= 0 && len(output) < c; i-- {
		index := (logBufferStart + i) % logBufferMaxEntries
		if logBuffer[index].level <= logLevel {
			output = append(output, fmt.Sprintf("%s %s - %s", logBuffer[index].time, logBuffer[index].level, logBuffer[index].log))
		}
	}
	return output
}
