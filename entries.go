package logviewer

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// format is how a file's entries are written.
type format uint8

const (
	// formatUndetected is a file without a line to tell its format by yet.
	formatUndetected format = iota
	// formatPlain is a file in an unknown format: each line is an entry.
	formatPlain
	// formatText is slog's text format, a line of key=value pairs, which
	// Laravel Go writes unless LOG_FORMAT is json.
	formatText
	// formatJSON is Laravel Go's JSON format, an object on each line.
	formatJSON
	// formatLaravel is the PHP Monolog format of laravel.log, where an entry
	// starts with "[2026-12-03 10:00:00] production.ERROR: " and may go on
	// over the next lines.
	formatLaravel
)

func (f format) fileType() FileType {
	switch f {
	case formatText, formatJSON, formatUndetected:
		return LaravelGo
	case formatLaravel:
		return Laravel
	}

	return Unknown
}

var (
	laravelHeader = regexp.MustCompile(`^\[(\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?)\] (\S+)\.([A-Za-z]+): ?`)
	jsonTime      = regexp.MustCompile(`"time":"([^"]*)"`)
	jsonLevel     = regexp.MustCompile(`"level":"([^"]*)"`)
)

// detectFormat tells a file's format by its first line that isn't blank.
func detectFormat(line []byte) format {
	line = bytes.TrimSpace(line)
	switch {
	case len(line) == 0:
		return formatUndetected
	case line[0] == '{' && jsonLevel.Match(line):
		return formatJSON
	case bytes.HasPrefix(line, []byte("time=")) && bytes.Contains(line, []byte(" level=")):
		return formatText
	case laravelHeader.Match(line):
		return formatLaravel
	}

	return formatPlain
}

// detect returns the type of the file at path by its first line that isn't
// blank. An empty file is a Laravel Go log that has nothing in it yet.
func detect(path string) (FileType, error) {
	f, err := os.Open(path)
	if err != nil {
		return Unknown, err
	}
	defer f.Close()

	r := bufio.NewReaderSize(f, 4096)
	var buf []byte
	for {
		head, n, err := readLine(r, buf[:0])
		buf = head
		if found := detectFormat(head); found != formatUndetected {
			return found.fileType(), nil
		}
		if errors.Is(err, io.EOF) || n == 0 {
			return LaravelGo, nil
		}
		if err != nil {
			return Unknown, err
		}
	}
}

// maxHead is how much of a line the index reads to find an entry's level
// and time.
const maxHead = 4096

// readLine reads a line, appending at most maxHead bytes of it to buf. It
// returns them, and the line's whole length with its newline.
func readLine(r *bufio.Reader, buf []byte) (head []byte, n int64, err error) {
	head = buf
	for {
		chunk, err := r.ReadSlice('\n')
		if room := maxHead - len(head); room > 0 {
			head = append(head, chunk[:min(len(chunk), room)]...)
		}
		n += int64(len(chunk))
		if !errors.Is(err, bufio.ErrBufferFull) {
			return head, n, err
		}
	}
}

// startsEntry reports whether a line starts an entry, rather than going on
// with the one before it.
func startsEntry(f format, line []byte) bool {
	if f == formatLaravel {
		return laravelHeader.Match(line)
	}

	return len(bytes.TrimSpace(line)) > 0
}

// Levels, as the PHP package names them.
const (
	levelDebug     = "DEBUG"
	levelInfo      = "INFO"
	levelNotice    = "NOTICE"
	levelWarning   = "WARNING"
	levelError     = "ERROR"
	levelCritical  = "CRITICAL"
	levelAlert     = "ALERT"
	levelEmergency = "EMERGENCY"
)

// normalizeLevel returns one of the levels for a level a log wrote, or ""
// for none. slog's WARN is WARNING, and a level between slog's, such as
// ERROR+4, is the one below it.
func normalizeLevel(level string) string {
	level = strings.ToUpper(strings.TrimSpace(level))
	if i := strings.IndexAny(level, "+-"); i > 0 {
		level = level[:i]
	}
	switch level {
	case "WARN", levelWarning:
		return levelWarning
	case levelDebug:
		return levelDebug
	case levelInfo:
		return levelInfo
	case levelNotice:
		return levelNotice
	case levelError:
		return levelError
	case levelCritical:
		return levelCritical
	case levelAlert:
		return levelAlert
	case levelEmergency:
		return levelEmergency
	}

	return ""
}

// levelName returns a level's name on the page, such as "Error".
func levelName(level string) string {
	if level == "" {
		return "None"
	}

	return level[:1] + strings.ToLower(level[1:])
}

// levelClass returns the class the page colors a level with.
func levelClass(level string) string {
	switch level {
	case levelDebug, levelInfo:
		return "info"
	case levelNotice:
		return "notice"
	case levelWarning:
		return "warning"
	case levelError, levelCritical, levelAlert, levelEmergency:
		return "danger"
	}

	return "none"
}

// headerMeta returns the level and the time of the entry that starts with
// line, or "" and the zero time when it has none.
func headerMeta(f format, line []byte, loc *time.Location) (string, time.Time) {
	switch f {
	case formatJSON:
		var level, at string
		if m := jsonLevel.FindSubmatch(line); m != nil {
			level = string(m[1])
		}
		if m := jsonTime.FindSubmatch(line); m != nil {
			at = string(m[1])
		}

		return normalizeLevel(level), parseTime(at, loc)
	case formatText:
		var level, at string
		for _, p := range parseLogfmt(string(line)) {
			switch p.key {
			case "level":
				level = p.value
			case "time":
				at = p.value
			}
		}

		return normalizeLevel(level), parseTime(at, loc)
	case formatLaravel:
		if m := laravelHeader.FindSubmatch(line); m != nil {
			return normalizeLevel(string(m[3])), parseTime(string(m[1]), loc)
		}
	}

	return "", time.Time{}
}

// timeLayouts are the times the logs write: with a T or a space, with or
// without a fraction of a second (which Go reads after the seconds of any
// layout), and with Z, an offset with or without a colon, or no zone.
var timeLayouts = []string{
	"2006-01-02T15:04:05Z07:00",
	"2006-01-02T15:04:05Z0700",
	"2006-01-02 15:04:05Z07:00",
	"2006-01-02 15:04:05Z0700",
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05",
}

// parseTime parses an entry's time. A time without a zone is in loc, which
// is Config.SourceTimezone.
func parseTime(s string, loc *time.Location) time.Time {
	if s == "" {
		return time.Time{}
	}
	for _, layout := range timeLayouts {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t
		}
	}

	return time.Time{}
}

// decoded is what an entry's text says beyond its level and time.
type decoded struct {
	message string
	context map[string]any
	extra   map[string]any
}

// decode reads an entry's message, context and extra values from its text.
func decode(f format, text string) decoded {
	switch f {
	case formatJSON:
		var fields map[string]any
		d := json.NewDecoder(strings.NewReader(text))
		d.UseNumber()
		if d.Decode(&fields) != nil {
			return decoded{message: text}
		}
		message, ok := fields["message"].(string)
		if !ok {
			message, _ = fields["msg"].(string)
		}
		for _, key := range []string{"time", "level", "message", "msg"} {
			delete(fields, key)
		}

		return decoded{message: message, context: fields}
	case formatText:
		var message string
		context := map[string]any{}
		for _, p := range parseLogfmt(text) {
			switch p.key {
			case "time", "level":
			case "msg":
				message = p.value
			default:
				context[p.key] = p.value
			}
		}

		return decoded{message: message, context: context}
	case formatLaravel:
		m := laravelHeader.FindStringSubmatch(text)
		if m == nil {
			return decoded{message: text}
		}
		message, context, extra := splitLaravel(text[len(m[0]):])
		if extra == nil {
			extra = map[string]any{}
		}
		extra["environment"] = m[2]

		return decoded{message: message, context: context, extra: extra}
	}

	return decoded{message: text}
}

// splitLaravel splits the rest of a laravel.log entry after its level into
// the message and what Monolog wrote after it as JSON: the context, then the
// extra values of processors, each as an object or as [] when empty. When
// there is only one, it is the context. An exception's context isn't valid
// JSON, since Laravel writes its stack trace's lines as they are, so the raw
// line breaks in it are escaped before it is read, as the PHP package does.
func splitLaravel(rest string) (message string, context, extra map[string]any) {
	s := strings.TrimRight(rest, " \r\n")

	var found []map[string]any
	for len(found) < 2 {
		at, value, ok := trailingJSON(s)
		if !ok {
			break
		}
		found = append(found, value)
		s = strings.TrimRight(s[:at], " ")
	}
	switch len(found) {
	case 2:
		return strings.TrimSpace(s), found[1], found[0]
	case 1:
		return strings.TrimSpace(s), found[0], nil
	}

	// A context cut short, such as by MaxEntrySize.
	const exception = ` {"exception":"`
	if i := strings.Index(s, exception); i >= 0 {
		// Monolog escaped the text as a JSON string, apart from its newlines.
		trace := jsonEscapes.Replace(strings.TrimSuffix(s[i+len(exception):], `"}`))

		return strings.TrimSpace(s[:i]), map[string]any{"exception": trace}, nil
	}

	message, _, _ = strings.Cut(s, "\n")

	return strings.TrimSpace(message), nil, nil
}

// maxJSONTries is how many starts of the JSON object at a text's end
// trailingJSON tries, which keeps it linear in the text's length.
const maxJSONTries = 64

// trailingJSON finds the JSON object, or the empty array, that s ends with
// after a space or at its start. It returns where it starts and its value,
// which is nil for [].
func trailingJSON(s string) (int, map[string]any, bool) {
	if s == "[]" || strings.HasSuffix(s, " []") || strings.HasSuffix(s, "\n[]") {
		return len(s) - 2, nil, true
	}
	if !strings.HasSuffix(s, "}") {
		return 0, nil, false
	}
	// The object's start is a { after a space, tried from the last one back,
	// whose braces, outside the object's strings, close at the end.
	end := len(s)
	for tries := 0; tries < maxJSONTries; tries++ {
		at := strings.LastIndex(s[:end], "{")
		if at < 0 {
			break
		}
		end = at
		if at > 0 && s[at-1] != ' ' && s[at-1] != '\n' {
			tries--

			continue
		}
		if closing(s[at:]) != len(s)-at {
			continue
		}
		var value map[string]any
		d := json.NewDecoder(strings.NewReader(rawLineBreaks.Replace(s[at:])))
		d.UseNumber()
		if d.Decode(&value) == nil {
			return at, value, true
		}
	}

	return 0, nil, false
}

// rawLineBreaks escapes the line breaks that Laravel leaves in JSON strings.
var rawLineBreaks = strings.NewReplacer("\r", `\r`, "\n", `\n`, "\t", `\t`)

// closing returns the length of the JSON object that s starts with, by its
// braces outside its strings, or -1 if it doesn't close.
func closing(s string) int {
	depth := 0
	inString := false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case inString && c == '\\':
			i++
		case c == '"':
			inString = !inString
		case inString:
		case c == '{':
			depth++
		case c == '}':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}

	return -1
}

var jsonEscapes = strings.NewReplacer(`\\`, `\`, `\/`, `/`, `\"`, `"`)

type pair struct{ key, value string }

// parseLogfmt reads the key=value pairs of a line of slog's text format,
// where a value with spaces or quotes is a quoted Go string.
func parseLogfmt(line string) []pair {
	var pairs []pair
	line = strings.TrimRight(line, "\r\n")
	for i := 0; i < len(line); {
		if line[i] == ' ' {
			i++

			continue
		}
		key, next := logfmtValue(line, i, true)
		i = next
		var value string
		if i < len(line) && line[i] == '=' {
			value, i = logfmtValue(line, i+1, false)
		}
		pairs = append(pairs, pair{key, value})
	}

	return pairs
}

// logfmtValue reads a quoted or a bare word starting at i. A key ends at
// '=' too.
func logfmtValue(line string, i int, key bool) (string, int) {
	if i < len(line) && line[i] == '"' {
		j := i + 1
		for j < len(line) && line[j] != '"' {
			if line[j] == '\\' {
				j++
			}
			j++
		}
		end := min(j+1, len(line))
		if unquoted, err := strconv.Unquote(line[i:end]); err == nil {
			return unquoted, end
		}

		return line[i:end], end
	}
	j := i
	for j < len(line) && line[j] != ' ' && (!key || line[j] != '=') {
		j++
	}

	return line[i:j], j
}
