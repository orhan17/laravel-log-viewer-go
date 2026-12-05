# Log Viewer for Laravel Go

A port of [opcodesio/log-viewer](https://github.com/opcodesio/log-viewer) to [Laravel Go](https://laravel.com/go): a page in your application that lists, searches and filters its log files, with the same interface as the PHP package.

- Reads the files of Laravel Go's `daily` log channel, in the text and the JSON format, and the `laravel.log` files of PHP Laravel applications
- Search with regular expressions, in one file or in all of them, and filter by level
- Folders, file sizes and times, newest or oldest first, and pages of 10 to 500 entries
- Each entry's context, such as the fields of a log line or a PHP exception's stack trace, and a link to it
- Download files and folders through signed links, clear the cache and delete files, as far as you allow
- Indexes each file once, then reads only what was added to it since

> **Status:** early release (`v0.x`). The API may change before `v1.0.0`; breaking changes will be listed in the release notes.

## Installation

```shell
go get github.com/orhan17/laravel-log-viewer-go
```

List the package in `bootstrap/app.go`:

```go
import logviewer "github.com/orhan17/laravel-log-viewer-go"

Packages: []laravel.Package{logviewer.New()},
```

Write your logs to files with the `daily` channel, such as `LOG_CHANNEL=stderr,daily`, and open `/log-viewer`.

The page uses the PHP package's compiled frontend, which comes with the Go module, so you don't need Node or a build step.

## Who may look

Logs hold what your application knows, so by default the page opens only when `APP_ENV` is `local` and answers 403 elsewhere, as in the PHP package.

To let your administrators in, add your authentication middleware and check the user it sets. `Middleware` runs first, so a guest gets your middleware's answer (a redirect to the login page or a 401), and `Authorize` runs last, after the user is known:

```go
logviewer.New(func(cfg *logviewer.Config) {
	cfg.Middleware = []web.Middleware{auth.Authenticate{}}
	cfg.Authorize = func(r *web.Request) bool {
		user := r.User[models.User]()
		return user != nil && user.IsAdmin
	}
})
```

For token or other stateless authentication, use `auth.Via(...)` as the middleware in the same way. An authenticated user that `Authorize` turns away gets a 403.

`CanDownload` and `CanDelete` decide about each file, and a folder can be downloaded or deleted when each of its files can:

```go
cfg.CanDelete = func(r *web.Request, file *logviewer.File) bool {
	return false // nobody deletes logs from the page
}
```

The page and its API are web routes, so they share the session and the CSRF protection of your other pages. Files are named by identifiers from the listing, never by paths, so a request can't reach a file outside the log directory, and symbolic links under it aren't followed. The directory itself may be a symbolic link, such as to a mounted volume.

## Log files

The page shows the `.log` files in `storage/logs` and the folders under it. Change which ones with patterns relative to the directory, where `*` matches within a name and `**` any number of folders:

```go
cfg.Directory = "/var/log/myapp"
cfg.Include = []string{"*.log", "workers/**/*.log"}
cfg.Exclude = []string{"archive/**"}
```

| Format | Written by | An entry is |
|---|---|---|
| Laravel Go, text | the `daily` channel with `LOG_FORMAT=text` (the default) | a line of `key=value` pairs; the pairs other than `time`, `level` and `msg` are the context |
| Laravel Go, JSON | the `daily` channel with `LOG_FORMAT=json` | a JSON object; its fields other than `time`, `level` and `message` are the context |
| Laravel | Monolog in a PHP Laravel application | `[2026-12-03 10:00:00] production.ERROR: message {"context"} {"extra"}` and the lines after it, with the exception's stack trace in the context; when only one object follows the message, it is the context |

A `laravel.log` writes its times without a time zone, in the PHP application's `app.timezone`, which is UTC unless changed. Set `LOG_VIEWER_SOURCE_TIMEZONE` to that zone if it isn't UTC; the times are shown in `LOG_VIEWER_TIMEZONE`.

slog's `WARN` is shown as Warning, and a level between slog's, such as `ERROR+4`, as the one below it. Files in other formats are hidden unless `ShowUnknownFiles` is set, which shows each of their lines as an entry.

## Searching

A query is a regular expression that ignores case, matched against an entry's whole text, so `payment|refund` finds either word and `order_id=4\d\d` finds orders 400 to 499. Queries are RE2 expressions, which run in linear time, so no query can take exponential time. A search still reads every entry of the files it searches, on every page of its results, so a query without a selected file reads every log file; a search stops when its request is canceled.

Each entry links to itself with a `log-index:` query, which the page opens expanded.

## Configuration

| Variable | Default | |
|---|---|---|
| `LOG_VIEWER_ENABLED` | `true` | registers the page and its API |
| `LOG_VIEWER_API_ONLY` | `false` | registers only the API, for a frontend of your own |
| `LOG_VIEWER_ROUTE_PATH` | `log-viewer` | where the page lives |
| `LOG_VIEWER_DIRECTORY` | `storage/logs` | the directory of the log files |
| `LOG_VIEWER_SHOW_UNKNOWN_FILES` | `false` | shows files in other formats |
| `LOG_VIEWER_BACK_TO_SYSTEM_URL` | `/` | where the back link goes |
| `LOG_VIEWER_BACK_TO_SYSTEM_LABEL` | `Back to <APP_NAME>` | the back link's text |
| `LOG_VIEWER_TIMEZONE` | the server's | the time zone the entries' times are shown in |
| `LOG_VIEWER_SOURCE_TIMEZONE` | `UTC` | the time zone of times written without one, such as a `laravel.log`'s, which are in the PHP application's `app.timezone` |
| `LOG_VIEWER_DATETIME_FORMAT` | `2006-01-02 15:04:05` | the Go layout of the entries' times; a PHP format such as `Y-m-d H:i:s` stops the application |
| `LOG_VIEWER_SHOW_SUPPORT_LINK` | `true` | shows the link to support the PHP package's author |

In code, `logviewer.Config` also has `Middleware`, `Authorize`, `CanDownload`, `CanDelete`, `Include`, `Exclude`, `PerPageOptions`, `PerPage`, `MaxEntrySize` (128 KB: longer entries are cut short in the page, but searches match their whole text), `MaxIndexSize` (128 MB: past it, the indexes used least recently are dropped) and `RootFolderPrefix`. An invalid setting stops the application with an error when it starts.

## API

The page calls a JSON API under the page's path, with the PHP package's routes, names and answers:

| Route | Name | |
|---|---|---|
| `GET api/folders?direction=` | `log-viewer.folders` | the folders and their files |
| `GET api/files?direction=` | `log-viewer.files` | the files |
| `GET api/logs?file=&query=&page=&per_page=&direction=&exclude_levels[]=&exclude_file_types[]=` | `log-viewer.logs` | a page of entries, their level counts and the pagination |
| `GET api/files/{file}/download/request` | `log-viewer.files.request-download` | a signed download link, valid for a minute |
| `GET api/folders/{folder}/download/request` | `log-viewer.folders.request-download` | a signed link to a zip file of the folder, valid for half an hour |
| `POST api/files/{file}/clear-cache`, `api/folders/{folder}/clear-cache`, `api/clear-cache-all` | | forgets the indexes |
| `DELETE api/files/{file}`, `api/folders/{folder}`, `POST api/delete-multiple-files` | | deletes files |
| `GET api/hosts` | `log-viewer.hosts` | the local host |

## Differences from the PHP package

- Laravel Go's text and JSON logs are read as well as PHP's `laravel.log`. The other formats of the PHP package (Horizon, Nginx, Apache, Postgres, Redis, Supervisor and HTTP access logs) aren't ported, and neither are custom log types.
- `Authorize`, `CanDownload` and `CanDelete` take the place of the `viewLogViewer`, `downloadLogFile` and `deleteLogFile` gates.
- Indexes live in memory, not in the cache, so each process builds its own after a restart. An index takes about 24 bytes for each entry, the indexes together stay under `MaxIndexSize`, and the indexes of files that are gone, such as after the daily channel's retention deleted them, are dropped when the files are next listed. A file is indexed in one pass when it's opened and only its new end afterwards, so `hasMoreResults` is always `false` and there is no chunked scanning. Requests for other files don't wait for a scan.
- Searches use Go's RE2 regular expressions, which have no lookarounds or backreferences.
- Remote hosts, the mail previews of logged mails, `shorter_stack_traces`, the `log-viewer:publish` command and custom views of the page aren't ported. The frontend comes with the module, so there are no assets to publish.
- File identifiers use SHA-256 instead of MD5, so links from the PHP package don't carry over.
- Each entry's time is shown in `Timezone` in the Go layout of `DatetimeFormat`, such as `2006-01-02 15:04:05` for PHP's `Y-m-d H:i:s`. Times without a zone are read in `SourceTimezone`, which takes the place of the PHP package reading them in `app.timezone`.

## Credits

The frontend in `public/` is the compiled interface of [opcodesio/log-viewer](https://github.com/opcodesio/log-viewer) v3.24.2 by arukompas, under the MIT license in [public/LICENSE.md](public/LICENSE.md).

## Contributing

Contributions are welcome, from bug reports to the features of the Laravel package that aren't ported yet. If you use the package and miss something, open an issue or send a pull request. [CONTRIBUTING.md](CONTRIBUTING.md) explains how to run the checks.

## License

MIT. See [LICENSE.md](LICENSE.md).
