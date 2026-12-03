package service

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	updateStateDir           = "/var/lib/novas"
	updateStatus             = updateStateDir + "/update.status"
	updateLog                = updateStateDir + "/update.log"
	updatePID                = updateStateDir + "/update.pid"
	updateWorkerUnit         = "novas-update"
	updateStatusProbeTimeout = 3 * time.Second
	updateStatusReadLimit    = 16 << 10
	updatePIDReadLimit       = 128
	updateLogReadLimit       = 1 << 20
	updateLogLineLimit       = 4 << 10
)

const updateLogTruncatedMarker = "...[truncated]"

var (
	backgroundUpdateMu sync.Mutex
	updateCommand      = "/usr/bin/novas"
	lastUpdateLaunch   time.Time
)

// StartBackgroundUpdate delegates the upgrade to the installed updater. The new
// process is detached so an SSH disconnect cannot interrupt it.
func StartBackgroundUpdate() (bool, string, error) {
	backgroundUpdateMu.Lock()
	defer backgroundUpdateMu.Unlock()
	if time.Since(lastUpdateLaunch) < 10*time.Second {
		return false, "", nil
	}

	status, err := GetUpdateStatus()
	if err != nil {
		return false, "", err
	}
	if running, _ := status["running"].(bool); running {
		return false, "", nil
	}

	if _, err := os.Stat(updateCommand); err != nil {
		return false, "", errors.New("未找到 novas 更新程序")
	}
	var runIDBytes [16]byte
	if _, err := rand.Read(runIDBytes[:]); err != nil {
		return false, "", fmt.Errorf("生成更新任务 ID 失败: %w", err)
	}
	runID := hex.EncodeToString(runIDBytes[:])
	command := exec.Command(updateCommand, "update", "--background")
	command.Env = append(os.Environ(), "NOVAS_UPDATE_RUN_ID="+runID)
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return false, "", err
	}
	command.Stdin = devNull
	command.Stdout = devNull
	command.Stderr = devNull
	if err := command.Start(); err != nil {
		_ = devNull.Close()
		return false, "", err
	}
	_ = devNull.Close()
	go func() { _ = command.Wait() }()
	lastUpdateLaunch = time.Now()
	return true, runID, nil
}

// GetUpdateStatus returns a small, safe status object for the local panel and
// the fleet page. The log is intentionally capped to prevent a large response.
func GetUpdateStatus() (map[string]interface{}, error) {
	return getUpdateStatusFromFiles(updateStatus, updatePID, updateLog)
}

func getUpdateStatusFromFiles(statusPath, pidPath, logPath string) (map[string]interface{}, error) {
	result := map[string]interface{}{
		"state":   "never",
		"message": "尚未执行后台更新",
		"logs":    []string{},
	}
	if raw, err := readUpdateStateFile(statusPath, updateStatusReadLimit); err == nil {
		for scanner := bufio.NewScanner(strings.NewReader(string(raw))); scanner.Scan(); {
			parts := strings.SplitN(scanner.Text(), "=", 2)
			if len(parts) != 2 {
				continue
			}
			switch parts[0] {
			case "state":
				result["state"] = parts[1]
			case "message":
				result["message"] = parts[1]
			case "updated_at":
				result["updatedAt"] = parts[1]
			case "run_id":
				result["runId"] = parts[1]
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("读取更新状态失败: %w", err)
	}
	if raw, err := readUpdateStateFile(pidPath, updatePIDReadLimit); err == nil {
		pidValue := strings.TrimSpace(string(raw))
		if strings.HasPrefix(pidValue, "systemd:") {
			unit := strings.TrimPrefix(pidValue, "systemd:")
			result["unit"] = unit
			result["running"] = systemdUnitActive(unit, updateStatusProbeTimeout)
		} else if pid, parseErr := strconv.Atoi(pidValue); parseErr == nil && pid > 0 {
			result["pid"] = pid
			if process, processErr := os.FindProcess(pid); processErr == nil && process.Signal(syscall.Signal(0)) == nil {
				result["running"] = true
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("读取更新进程状态失败: %w", err)
	}
	if lines, readErr := readUpdateLogTail(logPath); readErr == nil {
		result["logs"] = lines
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return nil, readErr
	}
	return result, nil
}

func systemdUnitActive(unit string, timeout time.Duration) bool {
	if unit != updateWorkerUnit {
		return false
	}
	_, err := runCommandOutput(timeout, "systemctl", "is-active", "--quiet", unit)
	return err == nil
}

func tailLines(raw []byte, limit int) []string {
	if limit < 1 {
		return []string{}
	}

	lines := make([]string, 0, limit)
	next := 0
	for start := 0; start < len(raw); {
		end := bytes.IndexByte(raw[start:], '\n')
		lineEnd := len(raw)
		if end >= 0 {
			lineEnd = start + end
		}
		line := truncateUpdateLogLine(raw[start:lineEnd])
		if len(lines) < limit {
			lines = append(lines, line)
		} else {
			lines[next] = line
			next = (next + 1) % limit
		}
		if end < 0 {
			break
		}
		start = lineEnd + 1
	}
	if len(lines) == limit && next > 0 {
		ordered := make([]string, 0, limit)
		ordered = append(ordered, lines[next:]...)
		ordered = append(ordered, lines[:next]...)
		lines = ordered
	}
	return lines
}

func readUpdateLogTail(path string) ([]string, error) {
	file, err := openUpdateRegularFile(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	end, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, fmt.Errorf("定位更新日志失败: %w", err)
	}
	start := end - updateLogReadLimit
	if start < 0 {
		start = 0
	}
	if _, err := file.Seek(start, io.SeekStart); err != nil {
		return nil, fmt.Errorf("定位更新日志失败: %w", err)
	}
	raw, err := io.ReadAll(io.LimitReader(file, updateLogReadLimit))
	if err != nil {
		return nil, fmt.Errorf("读取更新日志失败: %w", err)
	}
	if start > 0 {
		if newline := bytes.IndexByte(raw, '\n'); newline >= 0 {
			raw = raw[newline+1:]
		} else if len(raw) > updateLogLineLimit {
			// A single line can exceed the entire tail window. Keep its newest bytes.
			keep := updateLogLineLimit - len(updateLogTruncatedMarker)
			raw = append([]byte(updateLogTruncatedMarker), raw[len(raw)-keep:]...)
		}
	}
	return tailLines(raw, 100), nil
}

func readUpdateStateFile(path string, limit int64) ([]byte, error) {
	file, err := openUpdateRegularFile(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("state file exceeds %d-byte limit", limit)
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("state file exceeds %d-byte limit", limit)
	}
	return data, nil
}

func openUpdateRegularFile(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, errors.New("update state must be a regular file")
	}
	return file, nil
}

func truncateUpdateLogLine(line []byte) string {
	if len(line) <= updateLogLineLimit {
		return string(line)
	}
	end := updateLogLineLimit - len(updateLogTruncatedMarker)
	for end > 0 && !utf8.RuneStart(line[end]) {
		end--
	}
	return string(line[:end]) + updateLogTruncatedMarker
}
