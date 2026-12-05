package logviewer

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// search is what the logs API is asked for.
type search struct {
	query         string
	desc          bool
	excludeLevels []string
}

// ref is a found entry: the file's position in the searched files and the
// entry's in the file's index.
type ref struct {
	file  int32
	entry int32
}

// searched is the result of a search.
type searched struct {
	files   []*File
	indexes []*fileIndex
	refs    []ref
	// counts is how many found entries have each level, before the levels
	// the search leaves out.
	counts map[string]int
}

// logIndexPrefix starts a query for one entry by its index, as in the
// links of the API's entries.
const logIndexPrefix = "log-index:"

// run finds the entries of files that the query matches, in the files'
// order, newest first when desc is set. A query is a regular expression that
// ignores case, matched against an entry's whole text. RE2 has no
// backtracking, so a query can't make a search take exponential time, but a
// search still reads every entry of the files. It stops when ctx is done,
// such as when the request is canceled.
func (v *LogViewer) run(ctx context.Context, files []*File, s search) (*searched, error) {
	var (
		re       *regexp.Regexp
		logIndex = -1
	)
	switch {
	case strings.HasPrefix(s.query, logIndexPrefix):
		n, err := strconv.Atoi(strings.TrimPrefix(s.query, logIndexPrefix))
		if err != nil || n < 0 {
			return nil, fmt.Errorf("%q isn't a log index", strings.TrimPrefix(s.query, logIndexPrefix))
		}
		logIndex = n
	case s.query != "":
		var err error
		if re, err = regexp.Compile("(?i)" + s.query); err != nil {
			return nil, fmt.Errorf("invalid regular expression: %w", err)
		}
	}

	result := &searched{files: files, counts: map[string]int{}}
	for i, file := range files {
		ix, err := v.index(ctx, file.Path)
		if err != nil {
			return nil, err
		}
		result.indexes = append(result.indexes, ix)

		var found []ref
		keep := func(entry int) {
			level := ix.entries[entry].levelName()
			result.counts[level]++
			if !slices.Contains(s.excludeLevels, level) {
				found = append(found, ref{int32(i), int32(entry)})
			}
		}
		switch {
		case logIndex >= 0:
			if logIndex < len(ix.entries) {
				keep(logIndex)
			}
		case re != nil:
			if err := matching(ctx, file, ix, re, keep); err != nil {
				return nil, err
			}
		default:
			for entry := range ix.entries {
				keep(entry)
			}
		}
		if s.desc {
			slices.Reverse(found)
		}
		result.refs = append(result.refs, found...)
	}

	return result, nil
}

// matching calls keep with each entry of the file whose text re matches. It
// stops when ctx is done.
func matching(ctx context.Context, file *File, ix *fileIndex, re *regexp.Regexp, keep func(entry int)) error {
	f, err := os.Open(file.Path)
	if err != nil {
		return err
	}
	defer f.Close()

	er := newEntryReader(f, ix.size)
	for entry, m := range ix.entries {
		if entry%checkEvery == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		matched, err := er.match(ctx, m.pos, ix.length(entry), re)
		if err != nil {
			return err
		}
		if matched {
			keep(entry)
		}
	}

	return nil
}

// levelCount is a level's count in the logs API's answer.
type levelCount struct {
	Level      string `json:"level"`
	LevelName  string `json:"level_name"`
	LevelClass string `json:"level_class"`
	Count      int    `json:"count"`
	Selected   bool   `json:"selected"`
}

func (s *searched) levelCounts(excluded []string) []levelCount {
	counts := []levelCount{}
	for level, count := range s.counts {
		counts = append(counts, levelCount{
			Level:      level,
			LevelName:  levelName(level),
			LevelClass: levelClass(level),
			Count:      count,
			Selected:   !slices.Contains(excluded, level),
		})
	}
	slices.SortFunc(counts, func(a, b levelCount) int { return cmp.Compare(a.LevelName, b.LevelName) })

	return counts
}

// pageLink is a link of the pagination, as Laravel's paginator gives it.
type pageLink struct {
	URL    *string `json:"url"`
	Label  string  `json:"label"`
	Active bool    `json:"active"`
}

// pagination is the pagination of the logs API's answer, as Laravel's
// LengthAwarePaginator gives it.
type pagination struct {
	CurrentPage  int        `json:"current_page"`
	FirstPageURL string     `json:"first_page_url"`
	From         *int       `json:"from"`
	LastPage     int        `json:"last_page"`
	LastPageURL  string     `json:"last_page_url"`
	Links        []pageLink `json:"links"`
	LinksShort   []pageLink `json:"links_short"`
	NextPageURL  *string    `json:"next_page_url"`
	Path         string     `json:"path"`
	PerPage      int        `json:"per_page"`
	PrevPageURL  *string    `json:"prev_page_url"`
	To           *int       `json:"to"`
	Total        int        `json:"total"`
}

// paginate returns the pagination of total items, with page moved into the
// pages there are, and the first and last item's positions on it.
func paginate(path string, total, perPage, page int) (pagination, int, int) {
	last := max(int(math.Ceil(float64(total)/float64(perPage))), 1)
	page = min(max(page, 1), last)
	pageURL := func(n int) string { return path + "?" + url.Values{"page": {strconv.Itoa(n)}}.Encode() }
	optional := func(ok bool, n int) *string {
		if !ok {
			return nil
		}
		u := pageURL(n)

		return &u
	}

	p := pagination{
		CurrentPage:  page,
		FirstPageURL: pageURL(1),
		LastPage:     last,
		LastPageURL:  pageURL(last),
		NextPageURL:  optional(page < last, page+1),
		Path:         path,
		PerPage:      perPage,
		PrevPageURL:  optional(page > 1, page-1),
		Total:        total,
	}
	start := (page - 1) * perPage
	end := min(start+perPage, total)
	if start < end {
		from, to := start+1, end
		p.From, p.To = &from, &to
	}
	links := func(onEachSide int) []pageLink {
		links := []pageLink{{URL: p.PrevPageURL, Label: "&laquo; Previous"}}
		for _, n := range window(page, last, onEachSide) {
			if n == 0 {
				links = append(links, pageLink{Label: "..."})

				continue
			}
			u := pageURL(n)
			links = append(links, pageLink{URL: &u, Label: strconv.Itoa(n), Active: n == page})
		}

		return append(links, pageLink{URL: p.NextPageURL, Label: "Next &raquo;"})
	}
	p.Links = links(3)
	p.LinksShort = links(0)

	return p, start, end
}

// window returns the page numbers Laravel's UrlWindow links to, with 0 for
// each "...".
func window(page, last, onEachSide int) []int {
	pages := func(from, to int) []int {
		var numbers []int
		for n := from; n <= to; n++ {
			numbers = append(numbers, n)
		}

		return numbers
	}
	if last < onEachSide*2+8 {
		return pages(1, last)
	}
	size := onEachSide + 4
	switch {
	case page <= size:
		return slices.Concat(pages(1, size+onEachSide), []int{0}, pages(last-1, last))
	case page > last-size:
		return slices.Concat(pages(1, 2), []int{0}, pages(last-(size+onEachSide-1), last))
	}

	return slices.Concat(pages(1, 2), []int{0}, pages(page-onEachSide, page+onEachSide), []int{0}, pages(last-1, last))
}
