package logviewer

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestBytesForHumans(t *testing.T) {
	for size, want := range map[int64]string{
		0:             "0 bytes",
		1023:          "1023 bytes",
		1024:          "1.00 KB",
		1<<20 - 1:     "1024.00 KB",
		1 << 20:       "1.00 MB",
		3 * 1 << 29:   "1.50 GB",
		1<<30 - 1<<20: "1023.00 MB",
		5 * (1 << 30): "5.00 GB",
	} {
		if got := bytesForHumans(size); got != want {
			t.Errorf("%d: %q, want %q", size, got, want)
		}
	}
}

func TestWindowMatchesLaravelsUrlWindow(t *testing.T) {
	join := func(pages []int) string { return fmt.Sprint(pages) }
	for _, c := range []struct {
		page, last, onEachSide int
		want                   string
	}{
		{1, 13, 3, "[1 2 3 4 5 6 7 8 9 10 11 12 13]"},
		{1, 14, 3, "[1 2 3 4 5 6 7 8 9 10 0 13 14]"},
		{7, 30, 3, "[1 2 3 4 5 6 7 8 9 10 0 29 30]"},
		{8, 30, 3, "[1 2 0 5 6 7 8 9 10 11 0 29 30]"},
		{23, 30, 3, "[1 2 0 20 21 22 23 24 25 26 0 29 30]"},
		{24, 30, 3, "[1 2 0 21 22 23 24 25 26 27 28 29 30]"},
		{1, 7, 0, "[1 2 3 4 5 6 7]"},
		{4, 8, 0, "[1 2 3 4 0 7 8]"},
		{5, 9, 0, "[1 2 0 5 0 8 9]"},
	} {
		if got := join(window(c.page, c.last, c.onEachSide)); got != c.want {
			t.Errorf("page %d of %d, %d on each side: %s, want %s", c.page, c.last, c.onEachSide, got, c.want)
		}
	}
}

func TestDecode(t *testing.T) {
	if d := decode(formatJSON, `{"time":"2026-12-03T09:00:00Z","level":"info","msg":"from slog"}`); d.message != "from slog" || len(d.context) != 0 {
		t.Errorf("msg: %+v", d)
	}
	if d := decode(formatJSON, `{"time":`); d.message != `{"time":` {
		t.Errorf("broken JSON: %+v", d)
	}
	if d := decode(formatLaravel, "[2026-12-01 08:00:00] production.ERROR: First line\nsecond line\n"); d.message != "First line" || d.context != nil {
		t.Errorf("lines: %+v", d)
	}
	if d := decode(formatLaravel, "not a header"); d.message != "not a header" {
		t.Errorf("no header: %+v", d)
	}
	if d := decode(formatText, `time=2026-12-03T10:00:00Z level=INFO msg="a \"quoted\" word" "odd key"=1 flag broken="unterminated`); d.message != `a "quoted" word` || d.context["odd key"] != "1" || d.context["flag"] != "" || d.context["broken"] != `"unterminated` {
		t.Errorf("logfmt: %+v", d)
	}
}

func TestLevels(t *testing.T) {
	for given, want := range map[string]string{"warn": "WARNING", "WARNING": "WARNING", "ERROR+4": "ERROR", "INFO-2": "INFO", "notice": "NOTICE", "critical": "CRITICAL", "alert": "ALERT", "emergency": "EMERGENCY", "debug": "DEBUG", "trace": "", "": ""} {
		if got := normalizeLevel(given); got != want {
			t.Errorf("%q: %q, want %q", given, got, want)
		}
	}
	var classes []string
	for _, level := range []string{"DEBUG", "INFO", "NOTICE", "WARNING", "ERROR", "CRITICAL", "ALERT", "EMERGENCY", ""} {
		classes = append(classes, levelClass(level))
	}
	if want := []string{"info", "info", "notice", "warning", "danger", "danger", "danger", "danger", "none"}; !slices.Equal(classes, want) {
		t.Errorf("classes %q", classes)
	}
}

func TestTimes(t *testing.T) {
	baku := time.FixedZone("Baku", 4*3600)
	for given, want := range map[string]string{
		"2026-12-03T10:00:00.123+04:00":   "2026-12-03T06:00:00Z",
		"2026-12-03T10:00:00.123456+0400": "2026-12-03T06:00:00Z",
		"2026-12-03 10:00:00.5+04:00":     "2026-12-03T06:00:00Z",
		"2026-12-03 10:00:00":             "2026-12-03T06:00:00Z",
		"2026-12-03T10:00:00":             "2026-12-03T06:00:00Z",
		"2026-12-03 10:00:00.123456":      "2026-12-03T06:00:00Z",
		"2026-12-03T10:00:00.123456":      "2026-12-03T06:00:00Z",
	} {
		if got := parseTime(given, baku).UTC().Truncate(time.Second).Format(time.RFC3339); got != want {
			t.Errorf("%q: %s, want %s", given, got, want)
		}
	}
	if !parseTime("yesterday", baku).IsZero() {
		t.Error("a time that isn't one")
	}
}
