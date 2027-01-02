package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/pack"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/files"
)

const wazuhUsage = "wazuh pack export [--base N] [--out DIR] [--force]   write the rules and decoder for Wazuh 4.x to a folder"

// runWazuh is "wazuh pack export": the content pack for Wazuh 4.x from
// the catalogue built into this binary, the same files as
// contrib/wazuh/pack for the binary's version.
func runWazuh(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	usage := func() int {
		fmt.Fprintln(stderr, "neodesk-server: usage: neodesk-server "+wazuhUsage)
		return 2
	}
	if len(args) < 2 || args[0] != "pack" || args[1] != "export" {
		return usage()
	}
	fs := flag.NewFlagSet("wazuh pack export", flag.ContinueOnError)
	fs.SetOutput(stderr)
	base := fs.Int("base", pack.DefaultBase, fmt.Sprintf("rule id of the root rule; the pack uses this id and the next 999 (%d to %d)",
		pack.CustomFirst, pack.CustomLast))
	out := fs.String("out", "neodesk-wazuh-pack", "folder to write the files to; made when missing")
	force := fs.Bool("force", false, "replace files with the pack's names that the pack didn't write")
	if err := fs.Parse(args[2:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		return usage()
	}
	if err := pack.CheckBase(*base); err != nil {
		fmt.Fprintf(stderr, "neodesk-server: %v\n", err)
		return 2
	}
	p, err := pack.Generate(pack.Options{Base: *base})
	if err != nil {
		fmt.Fprintf(stderr, "neodesk-server: %v\n", err)
		return 1
	}
	// Every destination is checked before the first is written: a file
	// with a pack file's name that the pack didn't write stays
	var foreign []string
	for _, f := range p.Files {
		path := filepath.Join(*out, f.Name)
		fi, err := os.Lstat(path)
		switch {
		case errors.Is(err, os.ErrNotExist):
			continue
		case err != nil:
			fmt.Fprintf(stderr, "neodesk-server: %v\n", err)
			return 1
		case !fi.Mode().IsRegular():
			fmt.Fprintf(stderr, "neodesk-server: %s is not a regular file; not touching it\n", path)
			return 1
		}
		data, err := os.ReadFile(path)
		if err != nil {
			fmt.Fprintf(stderr, "neodesk-server: %v\n", err)
			return 1
		}
		if !pack.Ours(f.Name, data) {
			foreign = append(foreign, path)
		}
	}
	if len(foreign) > 0 && !*force {
		for _, path := range foreign {
			fmt.Fprintf(stderr, "neodesk-server: %s exists and is not a file of the pack\n", path)
		}
		fmt.Fprintln(stderr, "neodesk-server: nothing written; pick another --out, or --force to replace them")
		return 1
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		fmt.Fprintf(stderr, "neodesk-server: %v\n", err)
		return 1
	}
	for _, f := range p.Files {
		if err := files.Replace(filepath.Join(*out, f.Name), f.Data, 0o644); err != nil {
			fmt.Fprintf(stderr, "neodesk-server: %v\n", err)
			return 1
		}
	}
	fmt.Fprintf(stdout, "Wrote the NeoDesk content pack for Wazuh 4.x, version %d, rule ids %d to %d, to %s:\n",
		p.Version, p.Base, p.Base+999, *out)
	for _, f := range p.Files {
		where := "  (stays with the pack)"
		if f.Dir != "" {
			where = "  -> /var/ossec/" + f.Dir
		}
		fmt.Fprintf(stdout, "  %-24s%s\n", f.Name, where)
	}
	fmt.Fprintln(stdout, "contrib/wazuh/install.sh --pack "+*out+" installs it on a Wazuh manager.")
	return 0
}
