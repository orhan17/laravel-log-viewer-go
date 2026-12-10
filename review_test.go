package logviewer_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.laravel.com/web"

	logviewer "github.com/orhan17/laravel-log-viewer-go"
)

func TestLaravelExceptionsWithOtherContextKeysKeepTheirContext(t *testing.T) {
	a := newApp(t, map[string]string{"laravel.log": `[2026-12-01 08:10:00] production.ERROR: Division by zero {"userId":7,"exception":"[object] (DivisionByZeroError(code: 0): Division by zero at /app/Http.php:10)
[stacktrace]
#0 /app/index.php(5): App\\Http\\Kernel->handle(\"x\")
#1 {main}
"}
[2026-12-01 08:11:00] production.INFO: Braces {in the message} and a string {"request":"a}b{c","n":1}
`})
	got := a.logs(t, "direction=asc&file="+a.id(t, "laravel.log"))
	if len(got.Logs) != 2 {
		t.Fatalf("%d logs", len(got.Logs))
	}

	division := got.Logs[0]
	context, _ := division.Context.(map[string]any)
	exception, _ := context["exception"].(string)
	if division.Message != "Division by zero" || fmt.Sprint(context["userId"]) != "7" {
		t.Errorf("message %q, context %v", division.Message, division.Context)
	}
	if !strings.HasPrefix(exception, "[object] (DivisionByZeroError") || !strings.Contains(exception, "#1 {main}\n") || !strings.Contains(exception, `App\Http\Kernel->handle("x")`) {
		t.Errorf("exception %q", exception)
	}

	braces := got.Logs[1]
	if braces.Message != "Braces {in the message} and a string" || fmt.Sprint(braces.Context) != "map[n:1 request:a}b{c]" {
		t.Errorf("message %q, context %v", braces.Message, braces.Context)
	}
}

func TestLaravelContextAndExtraAreSplit(t *testing.T) {
	list := strings.TrimSuffix(strings.Repeat(`{"n":1},`, 100), ",")
	a := newApp(t, map[string]string{"laravel.log": `[2026-12-01 08:30:00] production.CRITICAL: Both {"user":{"id":1}} {"ip":"10.0.0.1"}
[2026-12-01 08:31:00] production.INFO: Extra only [] {"ip":"10.0.0.2"}
[2026-12-01 08:32:00] staging.INFO: Neither [] []
[2026-12-01 08:33:00] production.INFO: Sent payload:{"id":5}
[2026-12-01 08:34:00] production.INFO: Quoted {"q":"say \"}{\" now"}
[2026-12-01 08:35:00] production.INFO: Many braces {"items":[` + list + `]}
[2026-12-01 08:36:00] production.INFO: Sent {"id":5} as {x}
`})
	got := a.logs(t, "direction=asc&file="+a.id(t, "laravel.log"))
	if len(got.Logs) != 7 {
		t.Fatalf("%d logs", len(got.Logs))
	}
	// An object right after the text, without a space, is part of the
	// message, as Monolog puts a space before the context.
	if glued := got.Logs[3]; glued.Message != `Sent payload:{"id":5}` || fmt.Sprint(glued.Context) != "[]" {
		t.Errorf("glued: %q %v", glued.Message, glued.Context)
	}
	if quoted := got.Logs[4]; quoted.Message != "Quoted" || fmt.Sprint(quoted.Context) != `map[q:say "}{" now]` {
		t.Errorf("quoted: %q %v", quoted.Message, quoted.Context)
	}
	// An object in the middle of the message isn't the context.
	if middle := got.Logs[6]; middle.Message != `Sent {"id":5} as {x}` || fmt.Sprint(middle.Context) != "[]" {
		t.Errorf("middle: %q %v", middle.Message, middle.Context)
	}
	if many := got.Logs[5]; many.Message != "Many braces" || len(many.Context.(map[string]any)["items"].([]any)) != 100 {
		t.Errorf("many braces: %q", many.Message)
	}

	both, extraOnly, neither := got.Logs[0], got.Logs[1], got.Logs[2]
	if both.Message != "Both" || fmt.Sprint(both.Context) != "map[user:map[id:1]]" || fmt.Sprint(both.Extra) != "map[environment:production ip:10.0.0.1]" {
		t.Errorf("both: %q %v %v", both.Message, both.Context, both.Extra)
	}
	if extraOnly.Message != "Extra only" || fmt.Sprint(extraOnly.Context) != "[]" || fmt.Sprint(extraOnly.Extra) != "map[environment:production ip:10.0.0.2]" {
		t.Errorf("extra only: %q %v %v", extraOnly.Message, extraOnly.Context, extraOnly.Extra)
	}
	if neither.Message != "Neither" || fmt.Sprint(neither.Context) != "[]" || fmt.Sprint(neither.Extra) != "map[environment:staging]" {
		t.Errorf("neither: %q %v %v", neither.Message, neither.Context, neither.Extra)
	}
}

func TestLaravelTimesAreInTheSourceTimeZone(t *testing.T) {
	baku := time.FixedZone("Baku", 4*3600)
	log := map[string]string{"laravel.log": "[2026-12-01 08:00:00] production.INFO: Zone-less\n[2026-12-01 09:00:00+02:00] production.INFO: With an offset\n"}
	utc8 := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)

	// Zone-less times are UTC unless set, as Laravel's app.timezone is.
	a := newApp(t, log, func(cfg *logviewer.Config) { cfg.Timezone = baku })
	id := a.id(t, "laravel.log")
	got := a.logs(t, "direction=asc&file="+id)
	if *got.Logs[0].Datetime != "2026-12-01 12:00:00" || *got.Logs[0].Time != "12:00:00" || *got.Logs[1].Datetime != "2026-12-01 11:00:00" {
		t.Errorf("datetimes %q %q", *got.Logs[0].Datetime, *got.Logs[1].Datetime)
	}
	if f := a.files(t)["laravel.log"]; f.EarliestTimestamp != utc8.Unix() || f.LatestTimestamp != utc8.Add(-time.Hour).Unix() {
		t.Errorf("timestamps %d %d", f.EarliestTimestamp, f.LatestTimestamp)
	}

	// LOG_VIEWER_SOURCE_TIMEZONE sets the zone the PHP application logs in.
	a = newAppWith(t, log, map[string]string{"APP_ENV": "local", "LOG_VIEWER_SOURCE_TIMEZONE": "Asia/Baku", "LOG_VIEWER_TIMEZONE": "UTC"})
	got = a.logs(t, "direction=asc&file="+a.id(t, "laravel.log"))
	if *got.Logs[0].Datetime != "2026-12-01 04:00:00" || *got.Logs[1].Datetime != "2026-12-01 07:00:00" {
		t.Errorf("datetimes %q %q", *got.Logs[0].Datetime, *got.Logs[1].Datetime)
	}
}

func TestBadReviewSettingsStopTheApplication(t *testing.T) {
	for _, c := range []struct {
		name      string
		env       map[string]string
		configure func(cfg *logviewer.Config)
		want      string
	}{
		{"source time zone", map[string]string{"LOG_VIEWER_SOURCE_TIMEZONE": "Mars/Base"}, nil, "LOG_VIEWER_SOURCE_TIMEZONE"},
		{"nil source time zone", nil, func(cfg *logviewer.Config) { cfg.SourceTimezone = nil }, "source time zone is nil"},
		{"PHP format", map[string]string{"LOG_VIEWER_DATETIME_FORMAT": "Y-m-d H:i:s"}, nil, `"Y-m-d H:i:s" isn't a Go layout`},
		{"index size", nil, func(cfg *logviewer.Config) { cfg.MaxIndexSize = 0 }, "maximum index size"},
	} {
		var configure []func(cfg *logviewer.Config)
		if c.configure != nil {
			configure = append(configure, c.configure)
		}
		_, err := laravel.New(laravel.Options{
			Config:   laraveltest.Config(),
			Env:      config.NewEnv(c.env),
			Packages: []laravel.Package{logviewer.New(configure...)},
		})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error with %q", c.name, err, c.want)
		}
	}

	pkg := logviewer.New(func(cfg *logviewer.Config) { cfg.DatetimeFormat = "Jan 2 15:04" })
	laraveltest.New(t, laravel.Options{Packages: []laravel.Package{pkg}})
	if got := pkg.Config(); got.SourceTimezone != time.UTC || got.MaxIndexSize != 128<<20 || got.DatetimeFormat != "Jan 2 15:04" {
		t.Errorf("config %+v", got)
	}
}

type adminKey struct{}

// markAdmins is an application's middleware that tells Authorize who the
// request is from.
type markAdmins struct{}

func (markAdmins) Handle(r *web.Request, next web.Next) *web.Response {
	return next(r.WithContext(context.WithValue(r.Context(), adminKey{}, r.Header.Get("X-Admin") == "yes")))
}

type admin struct{ Name string }

func (a admin) AuthIdentifier() string    { return a.Name }
func (a admin) AuthPassword() string      { return "" }
func (a admin) AuthRememberToken() string { return "" }

func TestAuthorizeRunsAfterTheMiddleware(t *testing.T) {
	a := newAppWith(t, nil, map[string]string{"APP_ENV": "production"}, func(cfg *logviewer.Config) {
		cfg.Middleware = []web.Middleware{markAdmins{}}
		cfg.Authorize = func(r *web.Request) bool {
			isAdmin, _ := r.Context().Value(adminKey{}).(bool)
			return isAdmin
		}
	})
	a.GetJSON("/log-viewer/api/files").AssertForbidden()
	a.WithHeader("X-Admin", "yes").GetJSON("/log-viewer/api/files").AssertOK()
	a.WithHeader("X-Admin", "yes").Get("/log-viewer").AssertOK()

	// A guest gets the middleware's answer, not a 403.
	guarded := newAppWith(t, nil, map[string]string{"APP_ENV": "production"}, func(cfg *logviewer.Config) {
		cfg.Middleware = []web.Middleware{noTeapots{}}
		cfg.Authorize = func(*web.Request) bool { return false }
	})
	guarded.GetJSON("/log-viewer/api/files").AssertStatus(418)

	// Stateless authentication, as the README shows it.
	tokens := newAppWith(t, nil, map[string]string{"APP_ENV": "production"}, func(cfg *logviewer.Config) {
		cfg.Middleware = []web.Middleware{auth.Via(func(r *web.Request) (*admin, error) {
			if r.Header.Get("Authorization") != "Bearer secret" {
				return nil, nil
			}
			return &admin{Name: "root"}, nil
		})}
		cfg.Authorize = func(r *web.Request) bool {
			user := r.User[admin]()
			return user != nil && user.Name == "root"
		}
	})
	tokens.WithToken("secret").GetJSON("/log-viewer/api/files").AssertOK()
	tokens.GetJSON("/log-viewer/api/files").AssertUnauthorized()
}

func TestASymbolicallyLinkedDirectoryIsListed(t *testing.T) {
	target := t.TempDir()
	if err := os.MkdirAll(filepath.Join(target, "workers"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"app.log", filepath.Join("workers", "a.log")} {
		if err := os.WriteFile(filepath.Join(target, name), []byte(textLog), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a := newApp(t, nil)
	link := filepath.Join(a.dir, "linked-logs")
	if err := os.Symlink(target, link); err != nil {
		t.Skip(err)
	}
	a = newApp(t, nil, func(cfg *logviewer.Config) { cfg.Directory = link })

	files := a.files(t)
	if len(files) != 2 || files["app.log"].Path != filepath.Join(link, "app.log") || files["a.log"].Path != filepath.Join(link, "workers", "a.log") {
		t.Fatalf("files %+v", files)
	}
	got := a.logs(t, "file="+files["a.log"].Identifier)
	if len(got.Logs) != 5 {
		t.Errorf("%d logs", len(got.Logs))
	}
	folders := a.GetJSON("/log-viewer/api/folders").AssertOK().JSON[[]folderJSON]()
	paths := map[string]bool{}
	for _, f := range folders {
		paths[f.Path] = true
	}
	if len(folders) != 2 || !paths[link] || !paths[filepath.Join(link, "workers")] {
		t.Errorf("folders %+v", folders)
	}
}

func TestACanceledRequestStopsTheSearch(t *testing.T) {
	a := newApp(t, map[string]string{"app.log": textLog})
	id := a.id(t, "app.log")
	canceled := a.WithContext(func(ctx context.Context) context.Context {
		ctx, cancel := context.WithCancel(ctx)
		cancel()
		return ctx
	})
	got := canceled.GetJSON("/log-viewer/api/logs?query=payment&file=" + id).JSON[logsJSON]()
	if len(got.Logs) != 0 {
		t.Errorf("a canceled search found %q", messages(got.Logs))
	}
	if got := a.logs(t, "query=payment&file="+id); len(got.Logs) != 1 {
		t.Errorf("after the canceled one: %q", messages(got.Logs))
	}
}

func TestFolderPathsAndIdentifiersMatchTheirFiles(t *testing.T) {
	a := newApp(t, map[string]string{"workers/deep/a.log": textLog})
	folders := a.GetJSON("/log-viewer/api/folders").AssertOK().JSON[[]folderJSON]()
	if len(folders) != 1 || folders[0].Path != filepath.Join(a.logDir, "workers", "deep") || folders[0].Files[0].SubFolderIdentifier != folders[0].Identifier {
		t.Errorf("folders %+v", folders)
	}
}
