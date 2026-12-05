package logviewer

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
)

// newViewer returns the package with the default settings, reading the
// files in dir.
func newViewer(t *testing.T, dir string) *LogViewer {
	t.Helper()

	return &LogViewer{cfg: Config{
		Directory:      dir,
		Include:        []string{"*.log", "**/*.log"},
		Timezone:       time.UTC,
		SourceTimezone: time.UTC,
		DatetimeFormat: "2006-01-02 15:04:05",
		MaxEntrySize:   128 << 10,
		MaxIndexSize:   128 << 20,
	}}
}

// writeLog writes a log file in dir and returns its path.
func writeLog(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	return path
}

const reviewLog = "time=2026-12-03T10:00:00Z level=INFO msg=one\ntime=2026-12-03T10:01:00Z level=WARN msg=two\ntime=2026-12-03T10:02:00Z level=ERROR msg=three\n"

func TestAnEntryInTheIndexIsSmall(t *testing.T) {
	if size := unsafe.Sizeof(meta{}); size > 24 {
		t.Errorf("meta is %d bytes", size)
	}

	v := newViewer(t, t.TempDir())
	ix, err := v.index(context.Background(), writeLog(t, v.cfg.Directory, "app.log", reviewLog))
	if err != nil {
		t.Fatal(err)
	}
	var levels []string
	lines := strings.SplitAfter(reviewLog, "\n")
	for k, m := range ix.entries {
		levels = append(levels, m.levelName())
		if m.pos != int64(strings.Index(reviewLog, lines[k])) || ix.length(k) != int64(len(lines[k])) {
			t.Errorf("entry %d at %d is %d bytes, want %q", k, m.pos, ix.length(k), lines[k])
		}
	}
	if strings.Join(levels, " ") != "INFO WARNING ERROR" {
		t.Errorf("levels %q", levels)
	}
	if got := ix.entries[1].at(); !got.Equal(time.Date(2026, 12, 3, 10, 1, 0, 0, time.UTC)) {
		t.Errorf("time %v", got)
	}

	// Entries without a time keep none, and the times of the Unix epoch and
	// past 2262 are kept.
	for _, at := range []time.Time{{}, time.Unix(0, 0), time.Date(2300, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(1600, 1, 1, 0, 0, 0, 0, time.UTC)} {
		m := meta{}
		m.setTime(at)
		if got := m.at(); !got.Equal(at) {
			t.Errorf("%v came back as %v", at, got)
		}
	}
}

func TestIndexesOfFilesThatAreGoneAreDropped(t *testing.T) {
	v := newViewer(t, t.TempDir())
	gone := writeLog(t, v.cfg.Directory, "gone.log", reviewLog)
	kept := writeLog(t, v.cfg.Directory, "kept.log", reviewLog)
	for _, path := range []string{gone, kept} {
		if _, err := v.index(context.Background(), path); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	if _, err := v.listFiles(); err != nil {
		t.Fatal(err)
	}
	if v.indexes.cached(gone) != nil || v.indexes.cached(kept) == nil {
		t.Errorf("gone %v, kept %v", v.indexes.cached(gone) != nil, v.indexes.cached(kept) != nil)
	}
	if v.indexes.total != v.indexes.cached(kept).memory() {
		t.Errorf("total %d, want %d", v.indexes.total, v.indexes.cached(kept).memory())
	}

	// A directory that is gone takes its files' indexes along.
	if err := os.RemoveAll(v.cfg.Directory); err != nil {
		t.Fatal(err)
	}
	if files, err := v.listFiles(); err != nil || len(files) != 0 {
		t.Fatalf("files %v, %v", files, err)
	}
	if len(v.indexes.files) != 0 || v.indexes.total != 0 {
		t.Errorf("%d indexes, total %d", len(v.indexes.files), v.indexes.total)
	}
}

func TestTheIndexesStayUnderTheirSize(t *testing.T) {
	v := newViewer(t, t.TempDir())
	var paths []string
	for _, name := range []string{"a.log", "b.log", "c.log"} {
		paths = append(paths, writeLog(t, v.cfg.Directory, name, reviewLog))
	}
	index := func(path string) {
		t.Helper()
		if _, err := v.index(context.Background(), path); err != nil {
			t.Fatal(err)
		}
	}
	index(paths[0])
	one := v.indexes.total
	v.cfg.MaxIndexSize = 2 * one
	index(paths[1])
	index(paths[0]) // a is used again, so b is the least recently used
	index(paths[2])
	if v.indexes.cached(paths[0]) == nil || v.indexes.cached(paths[1]) != nil || v.indexes.cached(paths[2]) == nil || v.indexes.total != 2*one {
		t.Errorf("a %v, b %v, c %v, total %d of %d", v.indexes.cached(paths[0]) != nil, v.indexes.cached(paths[1]) != nil, v.indexes.cached(paths[2]) != nil, v.indexes.total, 2*one)
	}

	// An index bigger than the size is kept alone.
	v.cfg.MaxIndexSize = 1
	index(paths[1])
	if len(v.indexes.files) != 1 || v.indexes.cached(paths[1]) == nil || v.indexes.total != one {
		t.Errorf("%d indexes, total %d", len(v.indexes.files), v.indexes.total)
	}

	v.indexes.forget(paths[1])
	if v.indexes.total != 0 {
		t.Errorf("total %d after forgetting", v.indexes.total)
	}
	index(paths[0])
	v.indexes.forgetAll()
	if v.indexes.total != 0 || len(v.indexes.files) != 0 {
		t.Errorf("total %d after forgetting all", v.indexes.total)
	}
}

func TestTheIndexKeepsLittleSlack(t *testing.T) {
	v := newViewer(t, t.TempDir())
	ix, err := v.index(context.Background(), writeLog(t, v.cfg.Directory, "app.log", strings.Repeat(reviewLog, 300)))
	if err != nil {
		t.Fatal(err)
	}
	if len(ix.entries) != 900 || cap(ix.entries) > 900+900/8 {
		t.Errorf("%d entries, capacity %d", len(ix.entries), cap(ix.entries))
	}
}

func TestAScanDoesNotBlockOtherFiles(t *testing.T) {
	v := newViewer(t, t.TempDir())
	slow := writeLog(t, v.cfg.Directory, "slow.log", reviewLog)
	fast := writeLog(t, v.cfg.Directory, "fast.log", reviewLog)
	if _, err := v.index(context.Background(), fast); err != nil {
		t.Fatal(err)
	}
	other := writeLog(t, v.cfg.Directory, "other.log", reviewLog)

	release := make(chan struct{})
	started := make(chan struct{}, 4)
	var scans atomic.Int32
	v.indexes.onScan = func(path string) {
		if path == slow {
			scans.Add(1)
			started <- struct{}{}
			<-release
		}
	}

	var wg sync.WaitGroup
	results := make([]*fileIndex, 2)
	for i := range results {
		wg.Go(func() {
			ix, err := v.index(context.Background(), slow)
			if err != nil {
				t.Error(err)
			}
			results[i] = ix
		})
	}
	<-started

	done := make(chan struct{})
	go func() {
		defer close(done)
		v.indexes.cached(fast)
		if _, err := v.index(context.Background(), other); err != nil {
			t.Error(err)
		}
		if _, err := v.listFiles(); err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("other files waited for the scan of one")
	}
	// A request that is canceled while it waits for the scan stops waiting.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	gaveUp := make(chan error)
	go func() {
		_, err := v.index(canceled, slow)
		gaveUp <- err
	}()
	select {
	case err := <-gaveUp:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("the canceled wait: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("a canceled request waited for the scan")
		defer func() { <-gaveUp }()
	}
	// Give the second request for the slow file time to start a scan of its
	// own if it would.
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	<-done

	if n := scans.Load(); n != 1 {
		t.Errorf("the file was scanned %d times", n)
	}
	if results[0] == nil || results[0] != results[1] {
		t.Errorf("the requests got different indexes")
	}
}

func TestAFailedScanIsRetriedByTheNextRequest(t *testing.T) {
	v := newViewer(t, t.TempDir())
	path := writeLog(t, v.cfg.Directory, "app.log", reviewLog)
	release := make(chan struct{})
	started := make(chan struct{})
	first := true
	v.indexes.onScan = func(string) {
		if first {
			first = false
			close(started)
			<-release
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	failed := make(chan error)
	go func() {
		_, err := v.index(ctx, path)
		failed <- err
	}()
	<-started
	waited := make(chan *fileIndex)
	go func() {
		ix, err := v.index(context.Background(), path)
		if err != nil {
			t.Error(err)
		}
		waited <- ix
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	close(release)
	if err := <-failed; !errors.Is(err, context.Canceled) {
		t.Errorf("the canceled scan: %v", err)
	}
	if ix := <-waited; ix == nil || len(ix.entries) != 3 {
		t.Errorf("the waiting request got %v", ix)
	}
}

func TestSearchesStopWhenTheRequestIsCanceled(t *testing.T) {
	v := newViewer(t, t.TempDir())
	path := writeLog(t, v.cfg.Directory, "app.log", reviewLog)
	files, err := v.listFiles()
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	// Scanning a file that isn't indexed yet.
	if _, err := v.index(canceled, path); !errors.Is(err, context.Canceled) {
		t.Errorf("index: %v", err)
	}
	// Matching an indexed file.
	if _, err := v.run(context.Background(), files, search{}); err != nil {
		t.Fatal(err)
	}
	if _, err := v.run(canceled, files, search{query: "two"}); !errors.Is(err, context.Canceled) {
		t.Errorf("run: %v", err)
	}
	found, err := v.run(context.Background(), files, search{query: "two"})
	if err != nil || len(found.refs) != 1 {
		t.Errorf("run: %v, %d found", err, len(found.refs))
	}
}

func TestASearchDoesNotLoadABigEntryWhole(t *testing.T) {
	v := newViewer(t, t.TempDir())
	v.cfg.MaxEntrySize = 1024
	big := "time=2026-12-03T10:00:00Z level=INFO msg=\"" + strings.Repeat("abcdefgh", 512<<10) + " tail-marker\"\n"
	path := writeLog(t, v.cfg.Directory, "app.log", reviewLog+big+"time=2026-12-03T10:05:00Z level=INFO msg=last\n")
	files, err := v.listFiles()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.index(context.Background(), path); err != nil {
		t.Fatal(err)
	}

	for query, want := range map[string]int{
		"nothing-matches":               0,
		`tail-MARKER"$`:                 1,
		`^time=\S+ level=INFO msg="abc`: 1,
		"msg=last$":                     1,
		"msg=":                          5,
	} {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		found, err := v.run(context.Background(), files, search{query: query})
		runtime.ReadMemStats(&after)
		if err != nil {
			t.Fatal(err)
		}
		if len(found.refs) != want {
			t.Errorf("%s: %d found, want %d", query, len(found.refs), want)
		}
		if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 2<<20 {
			t.Errorf("%s: %d bytes allocated for a %d byte entry", query, allocated, len(big))
		}
	}

	// A canceled request stops reading a big entry.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f, err := os.Open(writeLog(t, v.cfg.Directory, "big.log", big))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	counted := &countingReader{r: f}
	er := &entryReader{f: f, r: bufio.NewReaderSize(counted, 4096)}
	if _, err := er.match(ctx, 0, int64(len(big)), regexp.MustCompile("nothing-matches")); !errors.Is(err, context.Canceled) {
		t.Errorf("match: %v", err)
	}
	if counted.n > 64<<10 {
		t.Errorf("a canceled match read %d bytes", counted.n)
	}
}

type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n

	return n, err
}

func TestEveryHeaderTimeIsParsed(t *testing.T) {
	baku := time.FixedZone("Baku", 4*3600)
	want := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	for _, separator := range []string{"T", " "} {
		for _, fraction := range []string{"", ".123456"} {
			for zone, offset := range map[string]time.Duration{"": 4 * time.Hour, "Z": 0, "+02:00": 2 * time.Hour, "+0200": 2 * time.Hour, "-0130": -90 * time.Minute, "-01:30": -90 * time.Minute} {
				at := "2026-12-01" + separator + "08:00:00" + fraction + zone
				line := []byte("[" + at + "] production.INFO: message\n")
				if detectFormat(line) != formatLaravel {
					t.Errorf("%s isn't a Laravel header", at)

					continue
				}
				level, got := headerMeta(formatLaravel, line, baku)
				if level != levelInfo || !got.Truncate(time.Second).Equal(want.Add(-offset)) {
					t.Errorf("%s: %s %v, want %v", at, level, got, want.Add(-offset))
				}
			}
		}
	}
}

func TestFolderIdentifiersComeFromOneHelper(t *testing.T) {
	v := newViewer(t, filepath.Join("var", "log"))
	if got, want := v.folderIdentifier("workers/deep"), shortHash(filepath.Join("var", "log", "workers", "deep")); got != want {
		t.Errorf("identifier %s, want %s", got, want)
	}
	if got, want := v.folderIdentifier(""), shortHash(filepath.Join("var", "log")); got != want {
		t.Errorf("root identifier %s, want %s", got, want)
	}
	if got, want := v.folderPath("workers/deep"), filepath.Join("var", "log", "workers", "deep"); got != want {
		t.Errorf("path %s, want %s", got, want)
	}
}
