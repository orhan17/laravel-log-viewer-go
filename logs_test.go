package logviewer_test

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"

	logviewer "github.com/orhan17/laravel-log-viewer-go"
)

func TestTheTextFormatIsReadNewestFirst(t *testing.T) {
	a := newApp(t, map[string]string{"laravel-2026-12-03.log": textLog})
	id := a.id(t, "laravel-2026-12-03.log")

	got := a.logs(t, "file="+id)
	if want := []string{"disk full", "cache", "payment failed", "slow query", "user signed in"}; !slices.Equal(messages(got.Logs), want) {
		t.Fatalf("messages %q, want %q", messages(got.Logs), want)
	}
	if got.File == nil || got.File.Identifier != id || got.File.Type.Value != "laravel-go" {
		t.Errorf("file %+v", got.File)
	}

	slow := got.Logs[3]
	if slow.Level != "WARNING" || slow.LevelName != "Warning" || slow.LevelClass != "warning" {
		t.Errorf("level %q %q %q", slow.Level, slow.LevelName, slow.LevelClass)
	}
	if *slow.Datetime != "2026-12-03 10:01:00" || *slow.Time != "10:01:00" {
		t.Errorf("time %q %q", *slow.Datetime, *slow.Time)
	}
	want := map[string]any{"ms": "1200", "sql": `select * from "orders"`}
	if fmt.Sprint(slow.Context) != fmt.Sprint(want) {
		t.Errorf("context %v, want %v", slow.Context, want)
	}
	if slow.Index != 1 || slow.FileIdentifier != id || slow.FilePosition != int64(strings.Index(textLog, "time=2026-12-03T10:01")) {
		t.Errorf("index %d, file %q, position %d", slow.Index, slow.FileIdentifier, slow.FilePosition)
	}
	if want := `time=2026-12-03T10:01:00.000Z level=WARN msg="slow query" ms=1200 sql="select * from \"orders\""`; *slow.FullText != want {
		t.Errorf("full text %q", *slow.FullText)
	}
	link := "http://example.com/log-viewer?" + (url.Values{"file": {id}, "query": {"log-index:1"}}).Encode()
	if slow.URL != link {
		t.Errorf("url %q, want %q", slow.URL, link)
	}

	if got.Logs[0].Level != "ERROR" || got.Logs[0].LevelClass != "danger" {
		t.Errorf("ERROR+4 is %q", got.Logs[0].Level)
	}
	if got.Logs[1].Level != "DEBUG" || got.Logs[1].LevelClass != "info" || got.Logs[4].LevelClass != "info" {
		t.Errorf("classes %q %q", got.Logs[1].LevelClass, got.Logs[4].LevelClass)
	}

	oldest := a.logs(t, "direction=asc&file="+id)
	if messages(oldest.Logs)[0] != "user signed in" {
		t.Errorf("oldest first: %q", messages(oldest.Logs))
	}
}

func TestTheJSONFormatKeepsItsFieldsAsTheContext(t *testing.T) {
	a := newApp(t, map[string]string{"laravel-2026-12-03.log": jsonLog})
	got := a.logs(t, "file="+a.id(t, "laravel-2026-12-03.log"))

	if want := []string{"crashed", "started"}; !slices.Equal(messages(got.Logs), want) {
		t.Fatalf("messages %q", messages(got.Logs))
	}
	crashed := got.Logs[0]
	if crashed.Level != "ERROR" || *crashed.Datetime != "2026-12-03 09:05:00" {
		t.Errorf("level %q, datetime %q", crashed.Level, *crashed.Datetime)
	}
	want := map[string]any{"type": "*errors.errorString", "stack": "goroutine 1 [running]:\nmain.main()"}
	if fmt.Sprint(crashed.Context) != fmt.Sprint(want) {
		t.Errorf("context %v", crashed.Context)
	}
	if fmt.Sprint(got.Logs[1].Context) != fmt.Sprint(map[string]any{"context": map[string]any{"request_id": "abc"}}) {
		t.Errorf("context %v", got.Logs[1].Context)
	}
	if len(got.Columns) != 3 || got.Columns[0].Label != "Datetime" || got.Columns[1].DataPath != "level" {
		t.Errorf("columns %+v", got.Columns)
	}
}

func TestLaravelLogsOfPHPApplications(t *testing.T) {
	a := newApp(t, map[string]string{"laravel.log": laravelLog})
	got := a.logs(t, "direction=asc&file="+a.id(t, "laravel.log"))

	if want := []string{"Order shipped", "Division by zero", "Plain notice", "Context and extra"}; !slices.Equal(messages(got.Logs), want) {
		t.Fatalf("messages %q", messages(got.Logs))
	}
	if got.File.Type.Value != "laravel" || got.File.Type.Name != "Laravel" {
		t.Errorf("type %+v", got.File.Type)
	}
	if len(got.Columns) != 4 || got.Columns[2].DataPath != "extra.environment" {
		t.Errorf("columns %+v", got.Columns)
	}

	shipped, division, notice, critical := got.Logs[0], got.Logs[1], got.Logs[2], got.Logs[3]
	if fmt.Sprint(shipped.Context) != "map[order:42]" || shipped.Extra["environment"] != "production" {
		t.Errorf("shipped %v %v", shipped.Context, shipped.Extra)
	}
	exception, _ := division.Context.(map[string]any)["exception"].(string)
	if !strings.HasPrefix(exception, "[object] (DivisionByZeroError") || !strings.Contains(exception, "#1 {main}") || !strings.Contains(exception, `App\Http\Kernel->handle("x")`) {
		t.Errorf("exception %q", exception)
	}
	if division.Level != "ERROR" || !strings.Contains(*division.FullText, "[stacktrace]") {
		t.Errorf("division %q %q", division.Level, *division.FullText)
	}
	if notice.Extra["environment"] != "local" || notice.LevelClass != "notice" || fmt.Sprint(notice.Context) != "[]" {
		t.Errorf("notice %v %q %v", notice.Extra, notice.LevelClass, notice.Context)
	}
	// Monolog's extra values follow the context.
	if critical.Message != "Context and extra" || fmt.Sprint(critical.Context) != "map[user:map[id:1]]" || fmt.Sprint(critical.Extra) != "map[environment:production ip:10.0.0.1]" {
		t.Errorf("critical %q %v %v", critical.Message, critical.Context, critical.Extra)
	}
	if *critical.Datetime != "2026-12-01 08:30:00" || critical.LevelClass != "danger" {
		t.Errorf("datetime %q", *critical.Datetime)
	}
}

func TestLevelsCanBeLeftOut(t *testing.T) {
	a := newApp(t, map[string]string{"app.log": textLog})
	id := a.id(t, "app.log")

	got := a.logs(t, "file="+id+"&exclude_levels[]=ERROR&exclude_levels[]=DEBUG")
	if want := []string{"slow query", "user signed in"}; !slices.Equal(messages(got.Logs), want) {
		t.Errorf("messages %q", messages(got.Logs))
	}

	var counts []string
	for _, c := range got.LevelCounts {
		counts = append(counts, fmt.Sprintf("%s:%s:%d:%t", c.Level, c.LevelName, c.Count, c.Selected))
	}
	if want := []string{"DEBUG:Debug:1:false", "ERROR:Error:2:false", "INFO:Info:1:true", "WARNING:Warning:1:true"}; !slices.Equal(counts, want) {
		t.Errorf("level counts %q", counts)
	}
}

func TestAQueryIsARegularExpressionThatIgnoresCase(t *testing.T) {
	a := newApp(t, map[string]string{"app.log": textLog})
	id := a.id(t, "app.log")

	got := a.logs(t, "file="+id+"&query="+url.QueryEscape("PAYMENT|slow"))
	if want := []string{"payment failed", "slow query"}; !slices.Equal(messages(got.Logs), want) {
		t.Errorf("messages %q", messages(got.Logs))
	}
	if len(got.LevelCounts) != 2 {
		t.Errorf("level counts of the found entries: %+v", got.LevelCounts)
	}
	// The whole line is searched, not only the message.
	if got := a.logs(t, "file="+id+"&query=card.declined"); !slices.Equal(messages(got.Logs), []string{"payment failed"}) {
		t.Errorf("messages %q", messages(got.Logs))
	}

	bad := a.logs(t, "file="+id+"&query="+url.QueryEscape("(unclosed"))
	if !strings.Contains(bad.Error, "invalid regular expression") || len(bad.Logs) != 0 || bad.Pagination != nil {
		t.Errorf("bad query: error %q, %d logs", bad.Error, len(bad.Logs))
	}
}

func TestALogIndexQueryShowsOneEntryExpanded(t *testing.T) {
	a := newApp(t, map[string]string{"app.log": textLog})
	id := a.id(t, "app.log")

	got := a.logs(t, "file="+id+"&query=log-index:2")
	if !slices.Equal(messages(got.Logs), []string{"payment failed"}) || !got.ExpandAutomatically {
		t.Errorf("messages %q, expand %t", messages(got.Logs), got.ExpandAutomatically)
	}
	if got := a.logs(t, "file="+id+"&query=log-index:9"); len(got.Logs) != 0 {
		t.Errorf("index past the end: %q", messages(got.Logs))
	}
	if got := a.logs(t, "file="+id+"&query=log-index:x"); got.Error == "" || got.ExpandAutomatically {
		t.Errorf("index x: error %q", got.Error)
	}
	if got := a.logs(t, "file="+id+"&query=index"); got.ExpandAutomatically {
		t.Error("a plain query expands")
	}
}

func TestAQueryWithoutAFileSearchesEveryFile(t *testing.T) {
	a := newApp(t, map[string]string{
		"a.log":       "time=2026-12-03T10:00:00Z level=INFO msg=\"needle in a\"\n",
		"b/b.log":     "time=2026-12-03T11:00:00Z level=INFO msg=\"needle in b\"\nsecond line\n",
		"laravel.log": "[2026-12-01 08:00:00] production.INFO: Needle in PHP\n",
	})
	a.touch(t, "a.log", day(1))
	a.touch(t, "b/b.log", day(2))
	a.touch(t, "laravel.log", day(3))

	got := a.logs(t, "query=needle")
	if want := []string{"Needle in PHP", "needle in b", "needle in a"}; !slices.Equal(messages(got.Logs), want) {
		t.Errorf("messages %q", messages(got.Logs))
	}
	if got.File != nil || len(got.Columns) != 3 {
		t.Errorf("file %+v, columns %+v", got.File, got.Columns)
	}
	if got.Logs[0].FileIdentifier != a.id(t, "laravel.log") {
		t.Errorf("file identifier %q", got.Logs[0].FileIdentifier)
	}

	got = a.logs(t, "query=needle&direction=asc&exclude_file_types[]=laravel")
	if want := []string{"needle in a", "needle in b"}; !slices.Equal(messages(got.Logs), want) {
		t.Errorf("messages %q", messages(got.Logs))
	}
	if got.LevelCounts[0].Count != 2 {
		t.Errorf("level counts %+v", got.LevelCounts)
	}

	none := a.logs(t, "")
	if none.Logs == nil || len(none.Logs) != 0 || none.Pagination != nil || none.File != nil || none.Columns != nil {
		t.Errorf("without a file or a query: %+v", none)
	}
	if none.Performance.Version != logviewer.Version || !strings.HasSuffix(none.Performance.MemoryUsage, " MB") || !strings.HasSuffix(none.Performance.RequestTime, "ms") {
		t.Errorf("performance %+v", none.Performance)
	}
	if none.PercentScanned != 100 || none.HasMoreResults {
		t.Errorf("scanned %v, more %t", none.PercentScanned, none.HasMoreResults)
	}
}

func TestLongEntriesAreCutShort(t *testing.T) {
	long := "time=2026-12-03T10:00:00Z level=INFO msg=\"" + strings.Repeat("x", 3000) + "\"\n"
	a := newApp(t, map[string]string{"app.log": long + "time=2026-12-03T10:00:01Z level=INFO msg=short\n"}, func(cfg *logviewer.Config) {
		cfg.MaxEntrySize = 1024
	})

	got := a.logs(t, "direction=asc&file="+a.id(t, "app.log"))
	if len(*got.Logs[0].FullText) != 1024 || got.Logs[0].Extra["log_text_incomplete"] != true || got.Logs[0].Extra["log_size_formatted"] != "2.97 KB" {
		t.Errorf("long entry: %d bytes, extra %v", len(*got.Logs[0].FullText), got.Logs[0].Extra)
	}
	if got.Logs[1].Extra["log_text_incomplete"] != nil || got.Logs[1].Message != "short" {
		t.Errorf("short entry: %v", got.Logs[1].Extra)
	}

	got = a.logs(t, "exclude_full_text=1&file="+a.id(t, "app.log"))
	if got.Logs[0].FullText != nil {
		t.Error("exclude_full_text kept the text")
	}
}

func TestUnknownFilesAreHiddenUnlessShown(t *testing.T) {
	files := map[string]string{"app.log": textLog, "other.log": "just a line\n\nanother line\n", "empty.log": "", "notes.txt": textLog}
	a := newApp(t, files)
	if got := a.files(t); len(got) != 2 || got["empty.log"].Type.Value != "laravel-go" {
		t.Errorf("files %v", got)
	}

	a = newApp(t, files, func(cfg *logviewer.Config) { cfg.ShowUnknownFiles = true })
	other := a.files(t)["other.log"]
	if other.Type.Value != "unknown" || other.Type.Name != "Unknown" {
		t.Fatalf("other.log: %+v", other)
	}
	got := a.logs(t, "direction=asc&file="+other.Identifier)
	if want := []string{"just a line", "another line"}; !slices.Equal(messages(got.Logs), want) {
		t.Errorf("messages %q", messages(got.Logs))
	}
	if got.Logs[0].Level != "" || got.Logs[0].LevelName != "None" || got.Logs[0].LevelClass != "none" || got.Logs[0].Datetime != nil {
		t.Errorf("plain entry %+v", got.Logs[0])
	}
	// Entries without times leave the file's timestamps at its last change.
	a.touch(t, "other.log", day(9))
	a.logs(t, "file="+other.Identifier)
	if f := a.files(t)["other.log"]; f.EarliestTimestamp != day(9).Unix() || f.LatestTimestamp != day(9).Unix() {
		t.Errorf("timestamps %d %d", f.EarliestTimestamp, f.LatestTimestamp)
	}
}

func TestAnUnknownFileIsNotFound(t *testing.T) {
	a := newApp(t, map[string]string{"app.log": textLog})
	got := a.logs(t, "file=nope")
	if got.File != nil || len(got.Logs) != 0 {
		t.Errorf("%+v", got)
	}
}
