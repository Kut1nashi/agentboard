package parser

import (
	"bytes"
	"io"
	"os"
	"strings"
)

const (
	// DefaultTailBytes limits how much of the end of a JSONL file is read.
	DefaultTailBytes int64 = 512 * 1024
	// DefaultHeadBytes limits how much of the beginning of a file is inspected for metadata.
	DefaultHeadBytes int64 = 16 * 1024
)

// readTailLines reads up to maxBytes from the end of path and returns non-empty complete lines.
// If the file is larger than maxBytes, the first partial line is discarded.
func readTailLines(path string, maxBytes int64) ([]string, os.FileInfo, bool, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultTailBytes
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, false, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, nil, false, err
	}

	size := info.Size()
	if size == 0 {
		return nil, info, false, nil
	}

	truncated := false
	offset := int64(0)
	if size > maxBytes {
		offset = size - maxBytes
		truncated = true
	}

	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, info, false, err
	}

	buf := make([]byte, size-offset)
	n, err := io.ReadFull(f, buf)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return nil, info, false, err
	}
	buf = buf[:n]

	if truncated {
		if idx := bytes.IndexByte(buf, '\n'); idx >= 0 {
			buf = buf[idx+1:]
		} else {
			// Single line larger than maxBytes; nothing safely parseable.
			return nil, info, true, nil
		}
	}

	rawLines := strings.Split(string(buf), "\n")
	lines := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		line = strings.TrimSpace(line)
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines, info, truncated, nil
}

// readHeadLines reads up to maxBytes from the beginning of path and returns complete lines.
func readHeadLines(path string, maxBytes int64, maxLines int) ([]string, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultHeadBytes
	}
	if maxLines <= 0 {
		maxLines = 8
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	buf := make([]byte, maxBytes)
	n, err := f.Read(buf)
	if err != nil && err != io.EOF {
		return nil, err
	}
	buf = buf[:n]

	rawLines := strings.Split(string(buf), "\n")
	lines := make([]string, 0, maxLines)
	for i, line := range rawLines {
		// If we hit buffer limit and this is the last segment, it may be partial.
		if n == len(buf) && i == len(rawLines)-1 && !bytes.HasSuffix(buf, []byte("\n")) {
			break
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		lines = append(lines, line)
		if len(lines) >= maxLines {
			break
		}
	}
	return lines, nil
}

func estimateContextPct(tokensIn, tokensCached, windowLimit int64) float64 {
	if windowLimit <= 0 {
		windowLimit = 200000
	}
	used := tokensIn
	if tokensCached > used {
		used = tokensCached
	}
	if used <= 0 {
		return 0
	}
	pct := (float64(used) / float64(windowLimit)) * 100.0
	if pct > 100 {
		pct = 100
	}
	// Round to one decimal place.
	return float64(int64(pct*10+0.5)) / 10
}

func truncateNote(s string, maxLen int) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen-1]) + "…"
}
