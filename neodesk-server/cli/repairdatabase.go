package cli

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/backup"
	"github.com/neodeskapp/neodesk/neodesk-server/console/updater"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/envvar"
)

const repairDatabaseUsage = "Usage: neodesk-server repair-database [--check | --yes]"

// RepairDatabase is "repair-database", the repair of the Backups page for a
// server whose console nobody can reach, as nobody can sign in while the
// audit log or the sessions are damaged. It says which tables are damaged
// and, on a yes, asks the server's next start to repair them
// (backup.RequestRepair). --yes answers for a script, --check only looks.
//
// --rows-before is for the installers, before they delete old backups
// (rowsBefore).
//
// It exits with 0 when nothing is damaged or the repair is asked for, 3 when
// --check found what a repair helps, 2 for wrong arguments and 1 otherwise.
func RepairDatabase(args []string, env Env) int {
	cwd, _ := os.Getwd()
	return repairDatabase(args, env, resetOptions{exists: func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}, cwd: cwd, stderr: env.Stderr})
}

func repairDatabase(args []string, env Env, opts resetOptions) int {
	o, e := env.Stdout, env.Stderr
	if slices.Equal(args, []string{"--rows-before"}) {
		return rowsBefore(env, opts)
	}
	yes, check := slices.Equal(args, []string{"--yes"}), slices.Equal(args, []string{"--check"})
	if len(args) > 0 && !yes && !check {
		fmt.Fprintln(e, repairDatabaseUsage)
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintf(e, "Error: %s\n", sqliteMessage(err))
		return 1
	}
	getenv := consoleEnv(env.Getenv)
	database := envvar.DatabaseFrom(getenv)
	if database.Postgres {
		fmt.Fprintln(e, "This server uses PostgreSQL. Repair the database with PostgreSQL's own tools.")
		return 1
	}
	path, err := sqlitePath(database.DSN, getenv, opts)
	if err != nil {
		return fail(err)
	}
	if path, err = filepath.Abs(path); err != nil {
		return fail(err)
	}
	if !opts.exists(path) {
		return fail(fmt.Errorf("found no database at %s. Set DB_PATH to the server's database, and run the command as a user who may open it", path))
	}
	if !check {
		fmt.Fprintf(o, "Reading %s\n", path)
	}
	damage, err := backup.FindDamage(context.Background(), path)
	if err != nil {
		return fail(err)
	}
	if len(damage.Unreadable)+len(damage.Index) == 0 {
		fmt.Fprintln(o, "No table is damaged. Nothing to repair.")
		return 0
	}
	if refused := backup.RepairRefuses(damage.Unreadable); len(refused) > 0 {
		return fail(&backup.ErrRepairRefused{Tables: refused})
	}
	if err := backup.RepairRoom(path, func(dir string) (int64, error) {
		free, _, _, err := updater.StatFree(dir)
		return free, err
	}); err != nil {
		return fail(err)
	}
	if len(damage.Unreadable) > 0 {
		fmt.Fprintf(o, "Damaged, and empty after the repair: %s\n", strings.Join(damage.Unreadable, ", "))
		fmt.Fprintln(o, "You can fill them from a backup afterwards, in the console under Settings, Backups & updates, Backups.")
	}
	if len(damage.Index) > 0 {
		fmt.Fprintf(o, "Only an index is damaged, so nothing gets lost: %s\n", strings.Join(damage.Index, ", "))
	}
	if check {
		return 3
	}
	fmt.Fprintln(o, "The damaged file stays next to the new one until you delete it.")
	if !yes {
		fmt.Fprint(o, "Repair the database at the next start of the server? [y/N] ")
		answer, _ := bufio.NewReader(env.Stdin).ReadString('\n')
		if answer = strings.ToLower(strings.TrimSpace(answer)); answer != "y" && answer != "yes" {
			fmt.Fprintln(o, "Nothing changed.")
			return 1
		}
	}
	who := "unknown"
	if u, err := user.Current(); err == nil && u.Username != "" {
		who = u.Username
	}
	host, _ := os.Hostname()
	if err := backup.RequestRepair(path, backup.RepairRequest{
		Tables: damage.Unreadable, IP: "local",
		By: fmt.Sprintf("the server's command line (system user %s on %s)", who, host),
	}); err != nil {
		return fail(err)
	}
	restart := "sudo systemctl restart neodesk-server, or restart the container"
	if env.GOOS == "windows" {
		restart = "Restart-Service NeoDeskServer"
	}
	fmt.Fprintf(o, "Now restart the server. It repairs the database before it opens it: %s\n", restart)
	return 0
}

// rowsBefore prints the time, in Unix seconds, from which on backups lack
// rows that only older ones have: when a repair emptied the first table no
// restore has filled. It prints 0 while a table is damaged, as nobody knows
// since when, and nothing when every backup is as good as the one before.
func rowsBefore(env Env, opts resetOptions) int {
	getenv := consoleEnv(env.Getenv)
	database := envvar.DatabaseFrom(getenv)
	if database.Postgres {
		return 0
	}
	path, err := sqlitePath(database.DSN, getenv, opts)
	if err != nil || !opts.exists(path) {
		return 0
	}
	damage, err := backup.FindDamage(context.Background(), path)
	if err != nil || len(damage.Unreadable) > 0 {
		fmt.Fprintln(env.Stdout, 0)
		return 0
	}
	state, err := backup.ReadRepairState(path)
	if err != nil {
		fmt.Fprintln(env.Stdout, 0)
		return 0
	}
	if since := state.EmptiedFirst(); !since.IsZero() {
		fmt.Fprintln(env.Stdout, since.Unix())
	}
	return 0
}
