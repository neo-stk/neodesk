package settings

import (
	"context"
	"errors"
	"github.com/neodeskapp/neodesk/neodesk-server/console/securitymail"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/advancedconfig"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/restart"
)

// general holds the routes of the settings area that are not about the
// branding.
type general struct {
	d     *kit.Deps
	log   *kit.Logger
	files *advancedconfig.Service
	// version is the product version (config.appVersion).
	version string
	// started is when the routes were registered, which stands for the
	// start of the process.
	started time.Time
	// cacheVersion is the version and the start in milliseconds
	// (app.locals.cacheVersion).
	cacheVersion string
	// passwordNotices mails the super admins that password sign-in was
	// turned off or on; nil sends nothing.
	passwordNotices func(ctx context.Context, off bool, how string)
}

func newGeneral(d *kit.Deps, log *kit.Logger) *general {
	g := &general{d: d, log: log, started: time.Now()}
	notices := securitymail.New(d)
	g.passwordNotices = notices.PasswordSignInChanged
	var consoleDir, dataDir, keysPath string
	getenv := func(string) string { return "" }
	if d.Config != nil {
		consoleDir, dataDir, keysPath = d.Config.ConsoleDir, d.Config.DataDir, d.Config.KeysPath
		g.version = d.Config.Version
		if d.Config.Getenv != nil {
			getenv = d.Config.Getenv
		}
	}
	g.cacheVersion = g.version + "." + strconv.FormatInt(g.started.UnixMilli(), 10)
	g.files = advancedconfig.New(advancedconfig.Options{
		ConsoleDir: consoleDir, DataDir: dataDir, KeysPath: keysPath, Getenv: getenv,
	})
	if d.Restart != nil {
		d.Restart.SetRollback("advanced-file", g.rollbackFile)
	}
	return g
}

// rollbackFile undoes a saved configuration file for the restart
// transaction: a file the save created is removed, one that was there gets
// its backup back.
func (g *general) rollbackFile(_ context.Context, descriptor *goapi.Object) error {
	return g.files.RestoreBackup(descriptor.Get("fileId"), descriptor.Get("backupPath"), descriptor.Get("created") == true)
}

// answer is {success, data} with data always present, also as null.
type answer struct {
	Success bool `json:"success"`
	Data    any  `json:"data"`
}

// answerMessage is {success, data, message}.
type answerMessage struct {
	Success bool   `json:"success"`
	Data    any    `json:"data"`
	Message string `json:"message"`
}

// failure is {success: false, error} with an error of any JSON type.
type failure struct {
	Success bool `json:"success"`
	Error   any  `json:"error"`
}

// statusOf is err.statusCode || 500.
func statusOf(err error) int {
	var refusal *restart.Error
	if errors.As(err, &refusal) {
		return refusal.StatusCode()
	}
	return http.StatusInternalServerError
}

// hostname is os.hostname().
func hostname() string {
	name, err := os.Hostname()
	if err != nil {
		return ""
	}
	return name
}

// heapUsed is process.memoryUsage().heapUsed: the bytes of the heap in
// use.
func heapUsed() uint64 {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	return mem.HeapAlloc
}

// serverError is kit.ServerError with the log of the group.
func (g *general) serverError(w http.ResponseWriter, r *http.Request, what string, err error) {
	kit.ServerError(w, r, g.log, what+":", err)
}
