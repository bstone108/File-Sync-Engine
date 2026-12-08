package structuredlog

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"sync"
	"time"
)

type Options struct {
	Level  string
	Output string
}

var (
	writeMu sync.Mutex
	current = sink{minLevel: severityInfo}
)

type sink struct {
	minLevel int
	writer   io.Writer
	closer   io.Closer
}

const (
	severityDebug = iota
	severityInfo
	severityWarn
	severityError
	severityOff
)

// Configure updates the process structured-log sink. Empty options keep the
// default behavior: info-and-above JSON lines written through log.Writer().
func Configure(opts Options) error {
	minLevel, err := parseLevel(opts.Level)
	if err != nil {
		return err
	}
	writer, closer, err := openOutput(opts.Output)
	if err != nil {
		return err
	}
	writeMu.Lock()
	defer writeMu.Unlock()
	if current.closer != nil {
		_ = current.closer.Close()
	}
	current = sink{minLevel: minLevel, writer: writer, closer: closer}
	return nil
}

// Reset restores the default info-level logger-backed sink and closes any
// configured file output. It is primarily useful for tests and embedders.
func Reset() {
	writeMu.Lock()
	defer writeMu.Unlock()
	if current.closer != nil {
		_ = current.closer.Close()
	}
	current = sink{minLevel: severityInfo}
}

// Event writes one structured JSON log record to the configured output.
// It intentionally bypasses log.Printf formatting so daemon log collectors can
// parse each line as JSON while tests and embedders can still redirect the
// standard logger output with log.SetOutput when no explicit output is set.
func Event(level, event, message string, fields map[string]any) {
	levelSeverity, err := parseLevel(level)
	if err != nil {
		levelSeverity = severityInfo
	}
	writeMu.Lock()
	defer writeMu.Unlock()
	if levelSeverity < current.minLevel || current.minLevel == severityOff {
		return
	}
	record := map[string]any{
		"ts":      time.Now().UTC().Format(time.RFC3339Nano),
		"level":   level,
		"event":   event,
		"message": message,
	}
	for key, value := range fields {
		if key == "ts" || key == "level" || key == "event" || key == "message" {
			continue
		}
		record[key] = value
	}
	data, err := json.Marshal(record)
	if err != nil {
		data = []byte(fmt.Sprintf(`{"ts":%q,"level":"error","event":"structured_log_error","message":%q}`, time.Now().UTC().Format(time.RFC3339Nano), err.Error()))
	}
	_, _ = outputWriter().Write(append(data, '\n'))
}

func outputWriter() io.Writer {
	if current.writer != nil {
		return current.writer
	}
	return log.Writer()
}

func parseLevel(level string) (int, error) {
	switch level {
	case "", "info":
		return severityInfo, nil
	case "debug":
		return severityDebug, nil
	case "warn":
		return severityWarn, nil
	case "error":
		return severityError, nil
	case "off":
		return severityOff, nil
	default:
		return 0, fmt.Errorf("invalid structured log level %q", level)
	}
}

func openOutput(output string) (io.Writer, io.Closer, error) {
	switch output {
	case "", "stderr":
		return nil, nil, nil
	case "stdout":
		return os.Stdout, nil, nil
	default:
		return openRotating(output)
	}
}

const (
	logRotateBytes = 20 << 20
	logRotateFiles = 5
)

type rotatingFile struct {
	mu   sync.Mutex
	path string
	file *os.File
	size int64
}

func openRotating(path string) (io.Writer, io.Closer, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	rot := &rotatingFile{path: path, file: file, size: info.Size()}
	return rot, rot, nil
}

func (r *rotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file == nil {
		return 0, os.ErrClosed
	}
	if r.size+int64(len(p)) > logRotateBytes {
		if err := r.rotate(); err != nil {
			return 0, err
		}
	}
	n, err := r.file.Write(p)
	r.size += int64(n)
	return n, err
}

func (r *rotatingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file == nil {
		return nil
	}
	err := r.file.Close()
	r.file = nil
	return err
}

func (r *rotatingFile) rotate() error {
	if r.file != nil {
		_ = r.file.Close()
		r.file = nil
	}
	_ = os.Remove(fmt.Sprintf("%s.%d", r.path, logRotateFiles))
	for i := logRotateFiles - 1; i >= 1; i-- {
		_ = os.Rename(fmt.Sprintf("%s.%d", r.path, i), fmt.Sprintf("%s.%d", r.path, i+1))
	}
	_ = os.Rename(r.path, r.path+".1")
	file, err := os.OpenFile(r.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	r.file = file
	r.size = 0
	return nil
}
