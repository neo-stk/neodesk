package cli

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/user"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/allowfrom"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/files"
)

const consoleAllowFromUsage = "Usage: neodesk-server console-allow-from clear | status"

// ConsoleAllowFrom is "console-allow-from clear | status", the way back in
// when the allowed networks of Settings, Sign-in leave out every address
// an admin can reach the console from. It needs a shell on the server: it
// works on the database the server uses, found as reset-password finds it.
//
//   - clear: empties the saved list, so everyone may sign in again. It
//     writes an audit entry (console_allow_from_cleared). While
//     CONSOLE_ALLOW_FROM sets the list, nothing changes: the list is the
//     environment file's, and the command says to edit it there.
//   - status: prints the list in force and where it comes from.
//
// The consoles take the change within a few seconds. It exits with 0 on
// success and 1 otherwise.
func ConsoleAllowFrom(args []string, env Env) int {
	cwd, _ := os.Getwd()
	return consoleAllowFrom(args, env, resetOptions{exists: files.Exists, cwd: cwd})
}

func consoleAllowFrom(args []string, env Env, opts resetOptions) int {
	o, e := env.Stdout, env.Stderr
	if len(args) != 1 || (args[0] != "clear" && args[0] != "status") {
		fmt.Fprintln(e, consoleAllowFromUsage)
		return 1
	}
	getenv := consoleEnv(env.Getenv)
	envList := strings.TrimSpace(getenv(allowfrom.EnvVar))
	ctx := context.Background()
	opts.stderr = env.Stderr
	db, dialect, err := openServerDatabase(ctx, getenv, opts)
	if err != nil {
		fmt.Fprintf(e, "Error: %s\n", sqliteMessage(err))
		return 1
	}
	defer db.Close()
	bind := func(query string) string {
		if dialect != "postgres" {
			return query
		}
		for n := 1; strings.Contains(query, "?"); n++ {
			query = strings.Replace(query, "?", fmt.Sprintf("$%d", n), 1)
		}
		return query
	}
	var value string
	err = db.QueryRowContext(ctx, bind(`SELECT value FROM server_config WHERE key = ?`), allowfrom.SettingKey).Scan(&value)
	if err != nil && err != sql.ErrNoRows {
		fmt.Fprintf(e, "Error: %s\n", sqliteMessage(err))
		return 1
	}
	saved := allowfrom.Entries(value)
	if args[0] == "status" {
		switch {
		case envList != "":
			fmt.Fprintf(o, "%s in the environment file sets the allowed networks: %s\n", allowfrom.EnvVar, envList)
			if _, _, err := allowfrom.Parse(envList); err != nil {
				fmt.Fprintf(o, "It can't be read (%v), so only this machine may sign in to the console.\n", err)
			}
		case len(saved) > 0:
			fmt.Fprintf(o, "Only these networks may sign in to the console (Settings, Sign-in): %s\n", strings.Join(saved, ", "))
		default:
			fmt.Fprintln(o, "Every network may sign in to the console.")
		}
		return 0
	}
	if envList != "" {
		fmt.Fprintf(o, "%s in the environment file sets the allowed networks: %s\n", allowfrom.EnvVar, envList)
		fmt.Fprintf(o, "Nothing changed. Edit or remove %s in the environment file, then restart neodesk-server.\n", allowfrom.EnvVar)
		return 1
	}
	if len(saved) == 0 {
		fmt.Fprintln(o, "Every network may sign in to the console already. Nothing changed.")
		return 0
	}
	if _, err := db.ExecContext(ctx, bind(`UPDATE server_config SET value = ? WHERE key = ?`), "", allowfrom.SettingKey); err != nil {
		fmt.Fprintf(e, "Error: %s\n", sqliteMessage(err))
		return 1
	}
	who := "unknown"
	if u, err := user.Current(); err == nil && u.Username != "" {
		who = u.Username
	}
	host, _ := os.Hostname()
	details := fmt.Sprintf("Console network restriction cleared from the server's command line (system user %s on %s): %s -> everyone",
		who, host, strings.Join(saved, ", "))
	if _, err := db.ExecContext(ctx, bind(`INSERT INTO audit_log (user_id, action, details, ip_address) VALUES (NULL, ?, ?, ?)`), "console_allow_from_cleared", details, "local"); err != nil {
		fmt.Fprintf(e, "Warning: the audit entry was not written: %s\n", sqliteMessage(err))
	}
	fmt.Fprintf(o, "Cleared the allowed networks (%s). Every network may sign in to the console again.\n", strings.Join(saved, ", "))
	return 0
}
