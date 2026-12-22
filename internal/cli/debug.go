package cli

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"

	"github.com/oversonv/snowman/internal/debuglog"
)

const debugLogMaxBytes int64 = 1 << 20

var debugURLPattern = regexp.MustCompile(`https?://[^\s"'<>]+`)

type debugLog struct {
	logger   *log.Logger
	file     *os.File
	path     string
	size     int64
	lockFile *os.File
	mu       sync.Mutex
}

// openDebugLog opens the debug log under the resolved data root (paths.Root),
// so root-on-Linux logs live in /snow/logs alongside the data they describe
// instead of recreating a legacy ~/snow tree that blocks root migration.
func openDebugLog(root string) (*debugLog, string, error) {
	dir := filepath.Join(root, "logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", fmt.Errorf("create debug log directory: %w", err)
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil || !dirInfo.IsDir() {
		return nil, "", fmt.Errorf("debug log directory is not a real directory")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, "", fmt.Errorf("secure debug log directory: %w", err)
	}
	path := filepath.Join(dir, "debug.log")
	lockPath := path + ".lock"
	if info, err := os.Lstat(lockPath); err == nil && !info.Mode().IsRegular() {
		return nil, "", fmt.Errorf("debug log lock path is not a regular file")
	} else if err != nil && !os.IsNotExist(err) {
		return nil, "", fmt.Errorf("inspect debug log lock: %w", err)
	}
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, "", fmt.Errorf("open debug log lock: %w", err)
	}
	if err := lockFile.Chmod(0o600); err != nil {
		lockFile.Close()
		return nil, "", fmt.Errorf("secure debug log lock: %w", err)
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX); err != nil {
		lockFile.Close()
		return nil, "", fmt.Errorf("lock debug log: %w", err)
	}
	locked := true
	defer func() {
		if locked {
			_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
			_ = lockFile.Close()
		}
	}()
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return nil, "", fmt.Errorf("debug log path is not a regular file")
		}
		if info.Size() >= debugLogMaxBytes {
			backup := path + ".1"
			if info, err := os.Lstat(backup); err == nil && !info.Mode().IsRegular() {
				return nil, "", fmt.Errorf("debug log backup path is not a regular file")
			} else if err != nil && !os.IsNotExist(err) {
				return nil, "", fmt.Errorf("inspect debug log backup: %w", err)
			}
			if err := os.Remove(backup); err != nil && !os.IsNotExist(err) {
				return nil, "", fmt.Errorf("rotate debug log backup: %w", err)
			}
			if err := os.Rename(path, backup); err != nil {
				return nil, "", fmt.Errorf("rotate debug log: %w", err)
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, "", fmt.Errorf("inspect debug log: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, "", fmt.Errorf("inspect debug log size: %w", err)
	}
	var size int64
	if info != nil {
		size = info.Size()
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, "", fmt.Errorf("open debug log: %w", err)
	}
	if err := file.Chmod(0o600); err != nil {
		file.Close()
		return nil, "", fmt.Errorf("secure debug log: %w", err)
	}
	entry := &debugLog{file: file, path: path, size: size, lockFile: lockFile}
	entry.logger = log.New(entry, "", log.LstdFlags|log.Lmicroseconds|log.LUTC)
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN); err != nil {
		file.Close()
		return nil, "", fmt.Errorf("unlock debug log: %w", err)
	}
	locked = false
	return entry, path, nil
}

func (l *debugLog) close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var closeErr error
	if l.lockFile != nil {
		if err := syscall.Flock(int(l.lockFile.Fd()), syscall.LOCK_EX); err != nil {
			closeErr = err
		} else {
			defer syscall.Flock(int(l.lockFile.Fd()), syscall.LOCK_UN)
		}
	}
	if l.file != nil {
		if err := l.file.Close(); closeErr == nil {
			closeErr = err
		}
		l.file = nil
	}
	if l.lockFile != nil {
		if err := l.lockFile.Close(); closeErr == nil {
			closeErr = err
		}
		l.lockFile = nil
	}
	return closeErr
}

// printf is the single choke point for every debug line: the fully
// formatted text is sanitized (URL credentials/query/fragment and
// control characters stripped) and length-capped here, so no call
// site can bypass sanitizeDebugText by formatting raw values itself.
func (l *debugLog) printf(format string, args ...any) {
	if l != nil && l.logger != nil {
		line := sanitizeDebugText(fmt.Sprintf(format, args...))
		if len(line) > 4096 {
			line = line[:4096] + "… [truncated]"
		}
		l.logger.Printf("%s", line)
	}
}

// Debugf implements debuglog.Logger, giving lower layers (which cannot
// import this package) access to the same sanitizing sink via the
// context plumbing in internal/debuglog.
func (l *debugLog) Debugf(format string, args ...any) {
	l.printf(format, args...)
}

func (l *debugLog) Write(data []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil || l.lockFile == nil {
		return 0, os.ErrClosed
	}
	if err := syscall.Flock(int(l.lockFile.Fd()), syscall.LOCK_EX); err != nil {
		return 0, err
	}
	defer syscall.Flock(int(l.lockFile.Fd()), syscall.LOCK_UN)
	if err := l.refreshFile(); err != nil {
		return 0, err
	}
	if l.size+int64(len(data)) > debugLogMaxBytes && l.size > 0 {
		if err := l.rotate(); err != nil {
			return 0, err
		}
	}
	if int64(len(data)) > debugLogMaxBytes {
		data = data[:debugLogMaxBytes]
	}
	n, err := l.file.Write(data)
	l.size += int64(n)
	return n, err
}

func (l *debugLog) refreshFile() error {
	pathInfo, err := os.Stat(l.path)
	if err != nil {
		return err
	}
	fileInfo, err := l.file.Stat()
	if err != nil {
		return err
	}
	if os.SameFile(pathInfo, fileInfo) {
		l.size = pathInfo.Size()
		return nil
	}
	if err := l.file.Close(); err != nil {
		return err
	}
	file, err := os.OpenFile(l.path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		l.file = nil
		return err
	}
	l.file = file
	l.size = pathInfo.Size()
	return nil
}

func (l *debugLog) rotate() error {
	backup := l.path + ".1"
	if info, err := os.Lstat(backup); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("debug log backup path is not a regular file")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := l.file.Close(); err != nil {
		return err
	}
	l.file = nil
	reopenCurrent := func() error {
		file, err := os.OpenFile(l.path, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		l.file = file
		if info, statErr := file.Stat(); statErr == nil {
			l.size = info.Size()
		}
		return nil
	}
	if err := os.Remove(backup); err != nil && !os.IsNotExist(err) {
		_ = reopenCurrent()
		return err
	}
	if err := os.Rename(l.path, backup); err != nil {
		_ = reopenCurrent()
		return err
	}
	file, err := os.OpenFile(l.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		rollbackErr := os.Rename(backup, l.path)
		reopenErr := reopenCurrent()
		if rollbackErr != nil {
			return fmt.Errorf("create rotated debug log: %v; restore previous log: %w", err, rollbackErr)
		}
		if reopenErr != nil {
			return fmt.Errorf("create rotated debug log: %v; reopen previous log: %w", err, reopenErr)
		}
		return err
	}
	l.file = file
	l.size = 0
	return nil
}

func sanitizeDebugText(value string) string {
	value = debugURLPattern.ReplaceAllStringFunc(value, func(raw string) string {
		trailing := ""
		for len(raw) > 0 && strings.ContainsRune(".,);]", rune(raw[len(raw)-1])) {
			trailing = raw[len(raw)-1:] + trailing
			raw = raw[:len(raw)-1]
		}
		parsed, err := url.Parse(raw)
		if err != nil {
			return "<redacted-url>" + trailing
		}
		parsed.User = nil
		parsed.RawQuery = ""
		parsed.ForceQuery = false
		parsed.Fragment = ""
		return parsed.String() + trailing
	})
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, value)
}

func logDebugError(logger *debugLog, err error) {
	if logger == nil || err == nil {
		return
	}
	logger.printf("error chain:")
	logErrorChain(logger, err, 0)
}

func logErrorChain(logger *debugLog, err error, depth int) {
	if err == nil || depth >= 16 {
		return
	}
	line := sanitizeDebugText(err.Error())
	if len(line) > 4096 {
		line = line[:4096] + "… [truncated]"
	}
	logger.printf("  [%d] %T: %s", depth, err, line)
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range joined.Unwrap() {
			logErrorChain(logger, child, depth+1)
		}
		return
	}
	logErrorChain(logger, errorsUnwrap(err), depth+1)
}

func errorsUnwrap(err error) error {
	type unwrapper interface{ Unwrap() error }
	if wrapped, ok := err.(unwrapper); ok {
		return wrapped.Unwrap()
	}
	return nil
}

type cliDebugLoggerKey struct{}

// contextWithDebugLogger carries logger in ctx under both the shared
// debuglog key (readable by app/transaction/repository) and the legacy
// cli-private key (still read by debugLoggerFromContext fallbacks and
// cli_context_test.go).
func contextWithDebugLogger(ctx context.Context, logger *debugLog) context.Context {
	ctx = debuglog.WithLogger(ctx, logger)
	return context.WithValue(ctx, cliDebugLoggerKey{}, logger)
}

func debugLoggerFromContext(ctx context.Context) *debugLog {
	if ctx == nil {
		return nil
	}
	if logger, ok := debuglog.FromContext(ctx).(*debugLog); ok && logger != nil {
		return logger
	}
	logger, _ := ctx.Value(cliDebugLoggerKey{}).(*debugLog)
	return logger
}

// logDebugEvent emits one structured line via the shared helper:
// "event=<name> k=v ...". It is a no-op when ctx carries no logger
// (debug off), and the sink sanitizes the formatted line.
func logDebugEvent(ctx context.Context, name string, fields ...any) {
	debuglog.Event(ctx, name, fields...)
}
