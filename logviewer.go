// Package logviewer is a port of opcodesio/log-viewer to Laravel Go: a page
// in your application that lists, searches and filters its log files, with
// the same Vue interface as the PHP package.
package logviewer

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

// Version is the package's version, which the page shows.
const Version = "0.1.1"

//go:embed public/app.js public/app.css public/img/*.png
var public embed.FS

//go:embed views/*.html
var views embed.FS

// Config is the package's settings.
type Config struct {
	// Enabled registers the routes. LOG_VIEWER_ENABLED sets it, and it is
	// true unless set.
	Enabled bool
	// APIOnly registers the JSON API without the page, for a frontend of
	// your own. LOG_VIEWER_API_ONLY sets it.
	APIOnly bool
	// Path is where the page lives, such as "log-viewer" for /log-viewer.
	// LOG_VIEWER_ROUTE_PATH sets it, and it is "log-viewer" unless set.
	Path string
	// Middleware runs on every route of the package after the web
	// middleware and before Authorize, such as an authentication middleware
	// that sets the user Authorize checks.
	Middleware []web.Middleware
	// Authorize decides who may open the page and use the API, after
	// Middleware ran. Unless set, it lets everyone in the local environment
	// in and nobody elsewhere.
	Authorize func(r *web.Request) bool
	// CanDownload decides whether the request may download a file, and
	// CanDelete whether it may delete one. Unless set, both allow it. A
	// folder can be downloaded or deleted when each of its files can.
	CanDownload func(r *web.Request, file *File) bool
	CanDelete   func(r *web.Request, file *File) bool

	// Directory holds the log files. LOG_VIEWER_DIRECTORY sets it, and it is
	// storage/logs unless set.
	Directory string
	// Include lists the files to show, as patterns relative to Directory,
	// where * matches within a name and ** any number of folders. It is
	// *.log and **/*.log unless set.
	Include []string
	// Exclude lists files to leave out, in the same form.
	Exclude []string
	// ShowUnknownFiles shows files in formats the package can't read, as
	// plain lines. LOG_VIEWER_SHOW_UNKNOWN_FILES sets it.
	ShowUnknownFiles bool

	// BackToSystemURL is where the page's back link goes, and
	// BackToSystemLabel its text. LOG_VIEWER_BACK_TO_SYSTEM_URL and
	// LOG_VIEWER_BACK_TO_SYSTEM_LABEL set them; the link goes to / and says
	// "Back to <app name>" unless set.
	BackToSystemURL   string
	BackToSystemLabel string
	// Timezone shows the entries' times in a time zone. LOG_VIEWER_TIMEZONE
	// sets it, and it is the server's local time zone unless set.
	Timezone *time.Location
	// SourceTimezone is the time zone of the times that a log wrote without
	// an offset, such as those of a PHP application's laravel.log, which are
	// in its app.timezone. They are shown in Timezone.
	// LOG_VIEWER_SOURCE_TIMEZONE sets it, and it is UTC unless set, as
	// app.timezone is.
	SourceTimezone *time.Location
	// DatetimeFormat is the Go layout of the entries' times, such as
	// "2006-01-02 15:04:05" for PHP's "Y-m-d H:i:s".
	// LOG_VIEWER_DATETIME_FORMAT sets it, and it is "2006-01-02 15:04:05"
	// unless set. A format without any of Go's layout elements, such as a
	// PHP format, stops the application.
	DatetimeFormat string
	// PerPageOptions are the page sizes to choose from, and PerPage the
	// default one, which must be among them.
	PerPageOptions []int
	PerPage        int
	// MaxEntrySize cuts the text of longer entries in the API's answers. It
	// is 128 KB unless set. Searches match an entry's whole text.
	MaxEntrySize int
	// MaxIndexSize is about how much memory the files' indexes may take
	// together, in bytes. Past it, the indexes used least recently are
	// dropped, and their files are read again when they are next opened. An
	// index takes about 24 bytes for each entry. It is 128 MB unless set.
	MaxIndexSize int64
	// RootFolderPrefix names Directory in the folder list. It is "root"
	// unless set.
	RootFolderPrefix string
	// ShowSupportLink shows the link to support the PHP package's author.
	// LOG_VIEWER_SHOW_SUPPORT_LINK sets it, and it is true unless set.
	ShowSupportLink bool
}

// LogViewer is the package. Install it with laravel.Options.Packages.
type LogViewer struct {
	configure []func(cfg *Config)
	cfg       Config
	app       config.App
	indexes   indexes
}

// New returns the package. Each configure function changes the settings
// that the package read from the environment.
func New(configure ...func(cfg *Config)) *LogViewer {
	return &LogViewer{configure: configure}
}

// Register installs the package in an application.
func (v *LogViewer) Register(app *laravel.Registrar) error {
	env := app.Env()
	v.app = app.Config().App
	cfg := Config{
		Enabled:           env.Bool("LOG_VIEWER_ENABLED", true),
		APIOnly:           env.Bool("LOG_VIEWER_API_ONLY", false),
		Path:              env.String("LOG_VIEWER_ROUTE_PATH", "log-viewer"),
		Directory:         env.String("LOG_VIEWER_DIRECTORY", v.app.StoragePath("logs")),
		Include:           []string{"*.log", "**/*.log"},
		ShowUnknownFiles:  env.Bool("LOG_VIEWER_SHOW_UNKNOWN_FILES", false),
		BackToSystemURL:   env.String("LOG_VIEWER_BACK_TO_SYSTEM_URL", "/"),
		BackToSystemLabel: env.String("LOG_VIEWER_BACK_TO_SYSTEM_LABEL", ""),
		Timezone:          time.Local,
		SourceTimezone:    time.UTC,
		DatetimeFormat:    env.String("LOG_VIEWER_DATETIME_FORMAT", "2006-01-02 15:04:05"),
		PerPageOptions:    []int{10, 25, 50, 100, 250, 500},
		PerPage:           25,
		MaxEntrySize:      128 * 1024,
		MaxIndexSize:      128 << 20,
		RootFolderPrefix:  "root",
		ShowSupportLink:   env.Bool("LOG_VIEWER_SHOW_SUPPORT_LINK", true),
	}
	for name, zone := range map[string]**time.Location{"LOG_VIEWER_TIMEZONE": &cfg.Timezone, "LOG_VIEWER_SOURCE_TIMEZONE": &cfg.SourceTimezone} {
		if value := env.String(name, ""); value != "" {
			location, err := time.LoadLocation(value)
			if err != nil {
				return fmt.Errorf("logviewer: %s: %w", name, err)
			}
			*zone = location
		}
	}
	for _, change := range v.configure {
		change(&cfg)
	}
	if err := cfg.check(); err != nil {
		return err
	}
	if !filepath.IsAbs(cfg.Directory) {
		cfg.Directory = filepath.Join(v.app.BasePath, cfg.Directory)
	}
	cfg.Path = strings.Trim(cfg.Path, "/")
	v.cfg = cfg

	if !cfg.Enabled {
		return nil
	}

	assets, err := fs.Sub(public, "public")
	if err != nil {
		return err
	}
	app.Assets("log-viewer", assets)
	templates, err := fs.Sub(views, "views")
	if err != nil {
		return err
	}
	app.Views("log-viewer", templates)
	app.Web(func(route *routing.Router, _ *config.Config) { v.routes(route) })

	return nil
}

// layoutReference is a time that a Go layout with any of its elements, such
// as 2006 or 15, formats to text other than the layout.
var layoutReference = time.Date(2026, 12, 3, 10, 4, 5, 0, time.UTC)

func (cfg *Config) check() error {
	var problems []error
	if cfg.Timezone == nil {
		problems = append(problems, errors.New("the time zone is nil"))
	}
	if cfg.SourceTimezone == nil {
		problems = append(problems, errors.New("the source time zone is nil"))
	}
	if strings.Trim(cfg.Path, "/") == "" {
		problems = append(problems, errors.New("the path is empty, which would take over every path of the application"))
	}
	if cfg.DatetimeFormat == "" {
		problems = append(problems, errors.New("the datetime format is empty"))
	} else if layoutReference.Format(cfg.DatetimeFormat) == cfg.DatetimeFormat {
		problems = append(problems, fmt.Errorf("the datetime format %q isn't a Go layout, such as \"2006-01-02 15:04:05\" for PHP's \"Y-m-d H:i:s\"", cfg.DatetimeFormat))
	}
	if !slices.Contains(cfg.PerPageOptions, cfg.PerPage) || slices.ContainsFunc(cfg.PerPageOptions, func(n int) bool { return n < 1 }) {
		problems = append(problems, fmt.Errorf("the page size %d isn't one of the positive options %v", cfg.PerPage, cfg.PerPageOptions))
	}
	if cfg.MaxEntrySize < 1 {
		problems = append(problems, errors.New("the maximum entry size isn't positive"))
	}
	if cfg.MaxIndexSize < 1 {
		problems = append(problems, errors.New("the maximum index size isn't positive"))
	}
	for _, pattern := range slices.Concat(cfg.Include, cfg.Exclude) {
		if err := checkPattern(pattern); err != nil {
			problems = append(problems, err)
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("logviewer: %w", errors.Join(problems...))
	}

	return nil
}

// Config returns the settings the package started with.
func (v *LogViewer) Config() Config {
	return v.cfg
}

// routes registers the page and the API the page calls, with the names of
// the PHP package's routes. Config.Middleware runs first, so Authorize can
// check the user it sets.
func (v *LogViewer) routes(route *routing.Router) {
	base := route.Prefix("/" + v.cfg.Path).Name("log-viewer.").Middleware(append(slices.Clone(v.cfg.Middleware), authorize{v})...)

	api := base.Prefix("/api")
	api.Get("/hosts", v.hosts).Name("hosts")
	api.Get("/folders", v.folders).Name("folders")
	api.Get("/folders/{folder}/download/request", v.requestFolderDownload).Name("folders.request-download")
	api.Get("/folders/{folder}/download", v.downloadFolder).Name("folders.download").Middleware(middleware.ValidateSignature{})
	api.Post("/folders/{folder}/clear-cache", v.clearFolderCache).Name("folders.clear-cache")
	api.Delete("/folders/{folder}", v.deleteFolder).Name("folders.delete")
	api.Get("/files", v.files).Name("files")
	api.Get("/files/{file}/download/request", v.requestFileDownload).Name("files.request-download")
	api.Get("/files/{file}/download", v.downloadFile).Name("files.download").Middleware(middleware.ValidateSignature{})
	api.Post("/files/{file}/clear-cache", v.clearFileCache).Name("files.clear-cache")
	api.Delete("/files/{file}", v.deleteFile).Name("files.delete")
	api.Post("/clear-cache-all", v.clearAllCaches).Name("files.clear-cache-all")
	api.Post("/delete-multiple-files", v.deleteFiles).Name("files.delete-multiple-files")
	api.Get("/logs", v.logs).Name("logs")

	if !v.cfg.APIOnly {
		// The page's own router handles the paths under it.
		base.Get("/", v.page).Name("index")
		base.Get("/{view...}", v.page)
	}
}

// authorize answers 403 to requests that Config.Authorize turns away. It
// runs after Config.Middleware.
type authorize struct{ v *LogViewer }

func (a authorize) Handle(r *web.Request, next web.Next) *web.Response {
	allowed := a.v.app.Env == config.Local
	if a.v.cfg.Authorize != nil {
		allowed = a.v.cfg.Authorize(r)
	}
	if !allowed {
		return web.Abort(403)
	}

	return next(r)
}

var _ laravel.Package = (*LogViewer)(nil)
