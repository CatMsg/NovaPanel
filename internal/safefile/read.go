package safefile

import (
	"fmt"
	"io"
	"os"
	"syscall"
)

const maxInt64 = int64(^uint64(0) >> 1)

// ReadRegularFile follows symlinks, rejects special files, and bounds bytes read.
func ReadRegularFile(path string, maxBytes int64) ([]byte, error) {
	if maxBytes < 0 || maxBytes == maxInt64 {
		return nil, fmt.Errorf("invalid maximum file size")
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("file must be a regular file")
	}
	if info.Size() > maxBytes {
		return nil, fmt.Errorf("file exceeds %d bytes (maximum)", maxBytes)
	}

	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file exceeds %d bytes (maximum)", maxBytes)
	}
	return data, nil
}
