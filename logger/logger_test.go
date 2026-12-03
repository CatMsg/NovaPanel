package logger

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/op/go-logging"
)

func TestLoggerExistsBeforeExplicitInitialization(t *testing.T) {
	if GetLogger() == nil {
		t.Fatal("bootstrap logger is nil")
	}
}

func TestLogBufferConcurrentAccessAndLimit(t *testing.T) {
	InitLogger(logging.ERROR)
	resetLogBufferForTest()

	const writers = 8
	const messages = 40
	var waitGroup sync.WaitGroup
	waitGroup.Add(writers)
	for writer := range writers {
		go func() {
			defer waitGroup.Done()
			for message := range messages {
				addToBuffer("INFO", fmt.Sprintf("%d-%d", writer, message))
				_ = GetLogs(10, "info")
			}
		}()
	}
	waitGroup.Wait()

	if got := len(GetLogs(25, "info")); got != 25 {
		t.Fatalf("GetLogs returned %d rows, want 25", got)
	}
	if got := len(GetLogs(10_000, "info")); got != writers*messages {
		t.Fatalf("GetLogs returned %d rows, want %d available rows", got, writers*messages)
	}
}

func TestLogBufferBoundsMessageAndTotalBytes(t *testing.T) {
	resetLogBufferForTest()
	addToBuffer("INFO", strings.Repeat("界", maxLogMessageBytes))
	logBufferMu.RLock()
	entry := logBuffer[(logBufferStart+logBufferCount-1)%logBufferMaxEntries]
	logBufferMu.RUnlock()
	if len(entry.log) > maxLogMessageBytes {
		t.Fatalf("stored message is %d bytes, max is %d", len(entry.log), maxLogMessageBytes)
	}
	if !utf8.ValidString(entry.log) {
		t.Fatal("truncated log message is not valid UTF-8")
	}
	if !strings.HasSuffix(entry.log, truncatedLogSuffix) {
		t.Fatalf("truncated message lacks marker: %q", entry.log[len(entry.log)-len(truncatedLogSuffix):])
	}

	for range logBufferMaxBytes/maxLogMessageBytes + 10 {
		addToBuffer("INFO", strings.Repeat("x", maxLogMessageBytes))
	}
	addToBuffer("ERROR", "latest-entry")
	logBufferMu.RLock()
	count, size := logBufferCount, logBufferBytes
	logBufferMu.RUnlock()
	if count > logBufferMaxEntries {
		t.Fatalf("buffer has %d entries, max is %d", count, logBufferMaxEntries)
	}
	if size > logBufferMaxBytes {
		t.Fatalf("buffer has %d message bytes, max is %d", size, logBufferMaxBytes)
	}
	if got := GetLogs(1, "error"); len(got) != 1 || !strings.Contains(got[0], "latest-entry") {
		t.Fatalf("latest entry was not retained: %#v", got)
	}
}

func TestLogBufferEntryLimitPreservesNewestAfterWrap(t *testing.T) {
	resetLogBufferForTest()
	for entry := range logBufferMaxEntries + 25 {
		addToBuffer("INFO", fmt.Sprintf("row-%d", entry))
	}
	logBufferMu.RLock()
	count := logBufferCount
	logBufferMu.RUnlock()
	if count != logBufferMaxEntries {
		t.Fatalf("buffer has %d entries, want %d", count, logBufferMaxEntries)
	}
	got := GetLogs(1, "info")
	if len(got) != 1 || !strings.Contains(got[0], fmt.Sprintf("row-%d", logBufferMaxEntries+24)) {
		t.Fatalf("ring buffer did not preserve newest entry: %#v", got)
	}
	oldestRetained := GetLogs(1000, "info")
	oldestInResult := fmt.Sprintf("row-%d", logBufferMaxEntries+24-999)
	if len(oldestRetained) != 1000 || !strings.Contains(oldestRetained[len(oldestRetained)-1], oldestInResult) {
		t.Fatalf("ring buffer order after wrap is incorrect: count=%d oldest=%q", len(oldestRetained), oldestRetained[len(oldestRetained)-1])
	}
}

func resetLogBufferForTest() {
	logBufferMu.Lock()
	clear(logBuffer)
	logBufferStart = 0
	logBufferCount = 0
	logBufferBytes = 0
	logBufferMu.Unlock()
}
