// Linux-only manual qualification helper. Flush and evict ONLY the owned test
// fixture's files after every writer has stopped. Never clears a host cache.
package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func main() {
	if len(os.Args) != 2 {
		panic("usage: cache-evict OWNED_STOPPED_FIXTURE_DIRECTORY")
	}
	root := filepath.Clean(os.Args[1])
	if !(strings.HasPrefix(root, "/qa/") || strings.HasPrefix(root, "/audit/") || root == "/var/lib/postgresql/data") {
		panic("only explicit qualification fixture paths are allowed")
	}
	var count, bytes int64
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("refusing nonregular fixture file %s", path)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		err = syscall.Fsync(fd)
		if err == nil {
			_, _, errno := syscall.Syscall6(syscall.SYS_FADVISE64, uintptr(fd), 0, 0, 4, 0, 0)
			if errno != 0 {
				err = errno
			}
		}
		closeErr := syscall.Close(fd)
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		count++
		bytes += info.Size()
		return nil
	})
	if err != nil {
		panic(err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(map[string]any{"files": count, "bytes": bytes, "scope": root}); err != nil {
		panic(err)
	}
}
