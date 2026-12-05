package logviewer

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unsafe"
)

// meta is an entry in a file's index: where its text starts, its time and
// its level. An entry's text goes on to the next entry's start, or to the
// end of the indexed file for the last one, so its length isn't stored. It
// takes 24 bytes, since a file may have millions of entries.
type meta struct {
	pos int64
	// sec and nsec are the entry's time as Unix seconds and nanoseconds
	// plus one, with nsec 0 for an entry without a time.
	sec   int64
	nsec  int32
	level uint8
}

// levels lists the levels by their code in meta, with "" for none.
var levels = []string{"", levelDebug, levelInfo, levelNotice, levelWarning, levelError, levelCritical, levelAlert, levelEmergency}

func (m *meta) setLevel(level string) {
	m.level = uint8(max(slices.Index(levels, level), 0))
}

func (m meta) levelName() string {
	return levels[m.level]
}

func (m *meta) setTime(t time.Time) {
	if t.IsZero() {
		m.sec, m.nsec = 0, 0

		return
	}
	m.sec, m.nsec = t.Unix(), int32(t.Nanosecond())+1
}

// at returns the entry's time, or the zero time when it has none.
func (m meta) at() time.Time {
	if m.nsec == 0 {
		return time.Time{}
	}

	return time.Unix(m.sec, int64(m.nsec-1))
}

// fileIndex lists a file's entries. It is never changed once stored, so
// requests may read it while another one indexes the file again.
type fileIndex struct {
	size    int64
	mod     time.Time
	head    string
	format  format
	entries []meta
}

// length returns the length of the text of the entry at k.
func (ix *fileIndex) length(k int) int64 {
	end := ix.size
	if k+1 < len(ix.entries) {
		end = ix.entries[k+1].pos
	}

	return end - ix.entries[k].pos
}

// indexOverhead is about what an index takes beyond its entries.
const indexOverhead = 512

// memory returns about how many bytes the index takes.
func (ix *fileIndex) memory() int64 {
	return int64(cap(ix.entries))*int64(unsafe.Sizeof(meta{})) + int64(len(ix.head)) + indexOverhead
}

// indexes keeps each file's index, so a request reads only the entries it
// shows, and only the new end of a file that grew since. Files are scanned
// without the lock, and a file is scanned by one request at a time.
type indexes struct {
	mu    sync.Mutex
	files map[string]*cachedIndex
	// total is the memory the indexes in files take together.
	total int64
	// clock counts the uses of the indexes, to tell which was used least
	// recently.
	clock uint64
	// scans are the files being scanned, which other requests for the same
	// file wait for.
	scans map[string]*scanning
	// onScan, when set, is called before a file is scanned, for tests.
	onScan func(path string)
}

type cachedIndex struct {
	ix   *fileIndex
	used uint64
}

// scanning is a scan in progress. ix and err are set before done is closed.
type scanning struct {
	done chan struct{}
	ix   *fileIndex
	err  error
}

func (ix *indexes) forget(path string) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	ix.drop(path)
}

func (ix *indexes) forgetAll() {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	clear(ix.files)
	ix.total = 0
}

// drop forgets the file's index. The lock must be held.
func (ix *indexes) drop(path string) {
	if c := ix.files[path]; c != nil {
		ix.total -= c.ix.memory()
		delete(ix.files, path)
	}
}

// prune forgets the indexes of the files that listed doesn't hold, such as
// those that a log's retention deleted.
func (ix *indexes) prune(listed map[string]bool) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	for path := range ix.files {
		if !listed[path] {
			ix.drop(path)
		}
	}
}

func (ix *indexes) cached(path string) *fileIndex {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if c := ix.files[path]; c != nil {
		return c.ix
	}

	return nil
}

// store keeps the file's index, then drops the indexes used least recently
// until the indexes take no more than limit bytes together, or only this
// one is left, which is never dropped since it was used last. The lock must
// be held.
func (ix *indexes) store(path string, next *fileIndex, limit int64) {
	ix.drop(path)
	if ix.files == nil {
		ix.files = map[string]*cachedIndex{}
	}
	ix.clock++
	ix.files[path] = &cachedIndex{ix: next, used: ix.clock}
	ix.total += next.memory()
	for ix.total > limit && len(ix.files) > 1 {
		var oldest string
		for other, c := range ix.files {
			if oldest == "" || c.used < ix.files[oldest].used {
				oldest = other
			}
		}
		ix.drop(oldest)
	}
}

// headSize is how much of a file's start tells whether it is still the file
// that was indexed, rather than a new one after a rotation.
const headSize = 256

// index returns the file's index. A file that only grew since it was
// indexed has only its new entries read, from its last entry on, since a
// laravel.log entry may have gone on over new lines. A request for a file
// that another request is scanning waits for that scan.
func (v *LogViewer) index(ctx context.Context, path string) (*fileIndex, error) {
	for {
		ix, wait, err := v.indexOnce(ctx, path)
		if wait == nil {
			return ix, err
		}
		select {
		case <-wait.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if wait.err == nil {
			return wait.ix, nil
		}
		// The scan failed, such as when its own request was canceled, so
		// this request tries itself.
	}
}

// indexOnce returns the file's index, or the scan of it to wait for.
func (v *LogViewer) indexOnce(ctx context.Context, path string) (*fileIndex, *scanning, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	head := make([]byte, headSize)
	n, err := f.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, nil, err
	}
	next := &fileIndex{size: info.Size(), mod: info.ModTime(), head: string(head[:n])}

	ixs := &v.indexes
	ixs.mu.Lock()
	var old *fileIndex
	if c := ixs.files[path]; c != nil {
		old = c.ix
		if old.size == next.size && old.mod.Equal(next.mod) && old.head == next.head {
			ixs.clock++
			c.used = ixs.clock
			ixs.mu.Unlock()

			return old, nil, nil
		}
	}
	if wait := ixs.scans[path]; wait != nil {
		ixs.mu.Unlock()

		return nil, wait, nil
	}
	scan := &scanning{done: make(chan struct{})}
	if ixs.scans == nil {
		ixs.scans = map[string]*scanning{}
	}
	ixs.scans[path] = scan
	onScan := ixs.onScan
	ixs.mu.Unlock()

	defer func() {
		ixs.mu.Lock()
		defer ixs.mu.Unlock()
		delete(ixs.scans, path)
		if scan.err == nil && scan.ix == nil {
			scan.err = errors.New("logviewer: the scan stopped")
		}
		if scan.ix != nil {
			ixs.store(path, scan.ix, v.cfg.MaxIndexSize)
		}
		close(scan.done)
	}()

	start := int64(0)
	if old != nil && next.size > old.size && strings.HasPrefix(next.head, old.head) && len(old.entries) > 0 {
		last := len(old.entries) - 1
		start = old.entries[last].pos
		next.format = old.format
		next.entries = old.entries[:last:last]
	}
	if onScan != nil {
		onScan(path)
	}
	if scan.err = v.scan(ctx, f, start, next); scan.err != nil {
		return nil, nil, scan.err
	}
	// Appending leaves up to twice the room the entries need.
	if room := cap(next.entries) - len(next.entries); room > len(next.entries)/8 {
		next.entries = slices.Clone(next.entries)
	}
	scan.ix = next

	return next, nil, nil
}

// checkEvery is how many lines or entries a scan or a search reads between
// checks of whether its request was canceled.
const checkEvery = 1024

// scan indexes the entries of f from start to the size it had when stat'd,
// so a line that is still being written is read again next time. It stops
// when ctx is done.
func (v *LogViewer) scan(ctx context.Context, f *os.File, start int64, ix *fileIndex) error {
	r := bufio.NewReaderSize(io.NewSectionReader(f, start, ix.size-start), 64<<10)
	pos := start
	var (
		buf   []byte
		cur   meta
		open  bool
		lines int
	)
	for {
		if lines%checkEvery == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		lines++
		head, n, err := readLine(r, buf[:0])
		buf = head
		if n == 0 {
			break
		}
		if ix.format == formatUndetected {
			ix.format = detectFormat(head)
		}
		if ix.format != formatUndetected && startsEntry(ix.format, head) {
			if open {
				ix.entries = append(ix.entries, cur)
			}
			level, at := headerMeta(ix.format, head, v.cfg.SourceTimezone)
			cur = meta{pos: pos}
			cur.setLevel(level)
			cur.setTime(at)
			open = true
		}
		pos += n
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
	}
	if open {
		ix.entries = append(ix.entries, cur)
	}

	return nil
}

// entryReader reads entries' texts from a file in the order of the file.
type entryReader struct {
	f      *os.File
	r      *bufio.Reader
	off    int64
	buf    []byte
	stream *bufio.Reader
}

func newEntryReader(f *os.File, size int64) *entryReader {
	return &entryReader{f: f, r: bufio.NewReaderSize(io.NewSectionReader(f, 0, size), 256<<10)}
}

// smallEntry is the length up to which an entry is matched in memory. A
// longer one is matched as it is read, so a search never holds more of an
// entry than this.
const smallEntry = 64 << 10

// match reports whether re matches the text of the entry at pos without its
// line ending, as the page shows it. The entry must come after the last one
// read. It stops when ctx is done.
func (er *entryReader) match(ctx context.Context, pos, length int64, re *regexp.Regexp) (bool, error) {
	if pos < er.off {
		return false, errors.New("logviewer: entries read out of order")
	}
	if err := er.discard(pos - er.off); err != nil {
		return false, err
	}
	if length <= smallEntry {
		if int64(cap(er.buf)) < length {
			er.buf = make([]byte, length)
		}
		buf := er.buf[:length]
		read, err := io.ReadFull(er.r, buf)
		er.off += int64(read)
		if err != nil {
			return false, err
		}

		return re.Match(bytes.TrimRight(buf, "\r\n")), nil
	}

	ending, err := lineEnding(er.f, pos, length)
	if err != nil {
		return false, err
	}
	text := &io.LimitedReader{R: &ctxReader{ctx: ctx, r: er.r}, N: length - ending}
	if er.stream == nil {
		er.stream = bufio.NewReaderSize(text, 16<<10)
	} else {
		er.stream.Reset(text)
	}
	matched := re.MatchReader(er.stream)
	if err := ctx.Err(); err != nil {
		return false, err
	}
	er.off += length - ending - text.N
	if err := er.discard(text.N + ending); err != nil {
		return false, err
	}

	return matched, nil
}

// discard skips n bytes.
func (er *entryReader) discard(n int64) error {
	for n > 0 {
		skipped, err := er.r.Discard(int(min(n, 1<<30)))
		n -= int64(skipped)
		er.off += int64(skipped)
		if err != nil {
			return err
		}
	}

	return nil
}

// lineEnding returns how many \r and \n bytes the entry at pos ends with.
func lineEnding(f *os.File, pos, length int64) (int64, error) {
	var tail [64]byte
	ending := int64(0)
	for ending < length {
		n := min(int64(len(tail)), length-ending)
		chunk := tail[:n]
		if _, err := f.ReadAt(chunk, pos+length-ending-n); err != nil {
			return 0, err
		}
		kept := len(bytes.TrimRight(chunk, "\r\n"))
		ending += n - int64(kept)
		if kept > 0 {
			break
		}
	}

	return ending, nil
}

// ctxReader reads from r until ctx is done.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}

	return c.r.Read(p)
}

// readAt returns the text of one entry, cut to limit bytes.
func readAt(f *os.File, pos, length int64, limit int) (string, error) {
	buf := make([]byte, min(length, int64(limit)))
	n, err := f.ReadAt(buf, pos)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}

	return strings.TrimRight(string(buf[:n]), "\r\n"), nil
}
