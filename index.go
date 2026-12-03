package logviewer

import (
	"bufio"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

// meta is an entry in a file's index: where its text is, its level and its
// time.
type meta struct {
	pos    int64
	length int64
	time   time.Time
	level  string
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

// indexes keeps each file's index, so a request reads only the entries it
// shows, and only the new end of a file that grew since.
type indexes struct {
	mu    sync.Mutex
	files map[string]*fileIndex
}

func (ix *indexes) forget(path string) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	delete(ix.files, path)
}

func (ix *indexes) forgetAll() {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	clear(ix.files)
}

func (ix *indexes) cached(path string) *fileIndex {
	ix.mu.Lock()
	defer ix.mu.Unlock()

	return ix.files[path]
}

// headSize is how much of a file's start tells whether it is still the file
// that was indexed, rather than a new one after a rotation.
const headSize = 256

// index returns the file's index. A file that only grew since it was
// indexed has only its new entries read, from its last entry on, since a
// laravel.log entry may have gone on over new lines.
func (v *LogViewer) index(path string) (*fileIndex, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	head := make([]byte, headSize)
	n, err := f.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}

	ix := &v.indexes
	ix.mu.Lock()
	defer ix.mu.Unlock()

	next := &fileIndex{size: info.Size(), mod: info.ModTime(), head: string(head[:n])}
	old := ix.files[path]
	if old != nil && old.size == next.size && old.mod.Equal(next.mod) && old.head == next.head {
		return old, nil
	}
	start := int64(0)
	if old != nil && next.size > old.size && strings.HasPrefix(next.head, old.head) && len(old.entries) > 0 {
		last := len(old.entries) - 1
		start = old.entries[last].pos
		next.format = old.format
		next.entries = old.entries[:last:last]
	}
	if err := v.scan(f, start, next); err != nil {
		return nil, err
	}

	if ix.files == nil {
		ix.files = map[string]*fileIndex{}
	}
	ix.files[path] = next

	return next, nil
}

// scan indexes the entries of f from start to the size it had when stat'd,
// so a line that is still being written is read again next time.
func (v *LogViewer) scan(f *os.File, start int64, ix *fileIndex) error {
	r := bufio.NewReaderSize(io.NewSectionReader(f, start, ix.size-start), 64<<10)
	pos := start
	var (
		buf  []byte
		cur  meta
		open bool
	)
	for {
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
			cur = meta{pos: pos}
			cur.level, cur.time = headerMeta(ix.format, head, v.cfg.Timezone)
			open = true
		}
		if open {
			cur.length = pos + n - cur.pos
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
	r   *bufio.Reader
	off int64
	buf []byte
}

func newEntryReader(f *os.File, size int64) *entryReader {
	return &entryReader{r: bufio.NewReaderSize(io.NewSectionReader(f, 0, size), 256<<10)}
}

// read returns the text of the entry, which must come after the last one
// read, cut to limit bytes when limit is positive.
func (er *entryReader) read(m meta, limit int) (string, error) {
	if m.pos < er.off {
		return "", errors.New("logviewer: entries read out of order")
	}
	if _, err := er.r.Discard(int(m.pos - er.off)); err != nil {
		return "", err
	}
	er.off = m.pos
	n := int(m.length)
	if limit > 0 {
		n = min(n, limit)
	}
	if cap(er.buf) < n {
		er.buf = make([]byte, n)
	}
	buf := er.buf[:n]
	read, err := io.ReadFull(er.r, buf)
	er.off += int64(read)
	if err != nil {
		return "", err
	}

	return strings.TrimRight(string(buf), "\r\n"), nil
}

// readAt returns the text of one entry, cut to limit bytes.
func readAt(f *os.File, m meta, limit int) (string, error) {
	buf := make([]byte, min(m.length, int64(limit)))
	n, err := f.ReadAt(buf, m.pos)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}

	return strings.TrimRight(string(buf[:n]), "\r\n"), nil
}
