package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/embedfs"
)

// platforms are what the releases are built for: which modules a server
// links depends on the system.
var platforms = []string{"linux/amd64", "linux/arm64", "linux/arm", "windows/amd64"}

// licenses are the licenses a module of the server may have, each with
// words only its text has. All of them go with the AGPL-3.0.
var licenses = []struct{ name, words string }{
	{"Apache-2.0", "Apache License Version 2.0, January 2004"},
	{"MIT", "Permission is hereby granted, free of charge, to any person obtaining a copy"},
	{"ISC", "Permission to use, copy, modify, and/or distribute this software for any purpose"},
	{"ISC", "Permission to use, copy, modify, and distribute this software for any purpose"},
	{"BSD-3-Clause", "endorse or promote products derived from this software"},
	{"BSD-2-Clause", "Redistribution and use in source and binary forms, with or without modification, are permitted"},
}

var licenseFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice)([-._].*)?$`)

const goItself = "Go, its standard library and runtime"

type module struct{ path, version, dir string }

// addLicenses puts the AGPL-3.0 and the license texts of the Go modules in
// front of the npm packages in the web app's licenses.txt in dist, so that
// every binary carries them all and serves them at /licenses.txt. server is
// neodesk-server. A module without a license we know is an error.
func addLicenses(dist, server string) (int, error) {
	own, err := os.ReadFile(filepath.Join(server, "..", "LICENSE"))
	if err != nil {
		return 0, fmt.Errorf("NeoDesk's own license: %w", err)
	}
	modules, err := linkedModules(server)
	if err != nil {
		return 0, err
	}
	goEnv, err := exec.Command("go", "env", "GOVERSION", "GOROOT").Output()
	if err != nil {
		return 0, fmt.Errorf("go env: %w", err)
	}
	version, root, _ := strings.Cut(strings.TrimSpace(strings.ReplaceAll(string(goEnv), "\r", "")), "\n")
	modules = append(modules, module{goItself, version, root})
	parts := []string{"NeoDesk server and console\n\n" + strings.TrimSpace(string(own))}
	var problems []string
	for _, m := range modules {
		text, name, err := licenseText(m)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		parts = append(parts, fmt.Sprintf("%s %s (%s)\n\n%s", m.path, m.version, name, text))
	}
	if len(problems) > 0 {
		return 0, errors.New(strings.Join(problems, "\n"))
	}

	file := filepath.Join(dist, "licenses.txt")
	at := time.Unix(0, 0)
	npm, err := os.ReadFile(file)
	switch {
	case err == nil:
		info, err := os.Stat(file)
		if err != nil {
			return 0, err
		}
		at = info.ModTime()
		parts = append(parts, strings.TrimSpace(string(npm)))
	case !errors.Is(err, fs.ErrNotExist):
		return 0, err
	}
	rule := "\n\n" + strings.Repeat("-", 72) + "\n\n"
	if err := os.WriteFile(file, []byte(strings.Join(parts, rule)+"\n"), 0o644); err != nil {
		return 0, err
	}
	// The web app's own time, so that the same build gives the same binary
	if err := os.Chtimes(file, at, at); err != nil {
		return 0, err
	}
	_, _, err = embedfs.Stamp(dist)
	return len(modules), err
}

// linkedModules are the modules with a package in the server for any of
// platforms.
func linkedModules(server string) ([]module, error) {
	found := map[string]module{}
	for _, platform := range platforms {
		goos, goarch, _ := strings.Cut(platform, "/")
		cmd := exec.Command("go", "list", "-deps",
			"-f", "{{with .Module}}{{if not .Main}}{{.Path}}\t{{.Version}}\t{{.Dir}}{{end}}{{end}}", ".")
		cmd.Dir = server
		cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("go list for %s: %w\n%s", platform, err, stderr.String())
		}
		for lines := bufio.NewScanner(bytes.NewReader(out)); lines.Scan(); {
			if f := strings.Split(lines.Text(), "\t"); len(f) == 3 {
				found[f[0]] = module{f[0], f[1], f[2]}
			}
		}
	}
	modules := make([]module, 0, len(found))
	for _, m := range found {
		modules = append(modules, m)
	}
	sort.Slice(modules, func(i, j int) bool { return modules[i].path < modules[j].path })
	return modules, nil
}

// licenseText is every license file of a module, also those of code it
// carries in a folder, and the license its main one gives.
func licenseText(m module) (text, name string, err error) {
	var texts []string
	seen := map[string]bool{}
	err = filepath.WalkDir(m.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// Go's own folders hold no other license that ends up in a binary
			if path != m.dir && (m.path == goItself || d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !licenseFile.MatchString(d.Name()) || strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		content := strings.TrimSpace(strings.ReplaceAll(string(raw), "\r\n", "\n"))
		if seen[content] {
			return nil
		}
		seen[content] = true
		if filepath.Dir(path) == m.dir {
			if name == "" {
				name = licenseName(content)
			}
			texts = append(texts, content)
			return nil
		}
		folder, err := filepath.Rel(m.dir, filepath.Dir(path))
		if err != nil {
			return err
		}
		texts = append(texts, filepath.ToSlash(folder)+":\n\n"+content)
		return nil
	})
	if err != nil {
		return "", "", err
	}
	if name == "" {
		return "", "", fmt.Errorf("%s %s: no license the server may ship. Read its license, and add it to licenses in cmd/embed-webui/licenses.go when it goes with the AGPL-3.0", m.path, m.version)
	}
	return strings.Join(texts, "\n\n"), name, nil
}

func licenseName(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	for _, l := range licenses {
		if strings.Contains(text, l.words) {
			return l.name
		}
	}
	return ""
}
