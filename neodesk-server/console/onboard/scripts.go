package onboard

import "strings"

// The install and run scripts of a code. base is the console's address
// (Console.Base: a scheme, a host name or address and a port, nothing a
// shell reads as code) and code a normalized code, so both go into single
// quotes as they are. app is normalized to "desktop" or "companion".

// InstallScript installs NeoDesk Companion (falling back to Desktop) for an
// invite on Linux or macOS and joins the server with --join <link>.
func InstallScript(base, code string) string {
	return InstallScriptForApp(base, code, "")
}

// InstallScriptForApp installs the client package for an invite on Linux or
// macOS. When app is "desktop", it requests NeoDesk Desktop directly;
// otherwise it prefers NeoDesk Companion and falls back to Desktop.
func InstallScriptForApp(base, code, app string) string {
	scriptApp := "companion"
	appQuery := ""
	if app == "desktop" {
		scriptApp = "desktop"
		appQuery = "&app=desktop"
	}
	return strings.NewReplacer(
		"@BASE@", base,
		"@CODE@", code,
		"@APP@", scriptApp,
		"@APP_QUERY@", appQuery,
	).Replace(installScript)
}

// WindowsInstallScript returns the PowerShell installer for an invite: it
// detects the processor architecture, downloads the setup exe to TEMP under
// the code's file name, and starts it.
func WindowsInstallScript(base, code, fileHost, app string) string {
	normCode := Normalize(code)
	fileName := "NeoDesk-Setup-" + normCode + ".exe"
	if fileHost != "" {
		fileName = "NeoDesk-Setup-" + fileHost + "-" + normCode + ".exe"
	}
	appQuery := ""
	if app == "desktop" {
		appQuery = "&app=desktop"
	}
	return strings.NewReplacer(
		"@BASE@", psQuote(base),
		"@CODE@", psQuote(normCode),
		"@FILE@", psQuote(fileName),
		"@APP_QUERY@", appQuery,
	).Replace(windowsInstallScript)
}

func psQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// RunScript starts quick support from the package in the person's cache
// folder, without root and without installing anything: neodesk --join
// <support link>. The package is NeoDesk Companion's tar.gz, which holds
// the app's files below root/ as its Debian package installs them, or
// Desktop's portable tar.gz with neodesk at the top.
func RunScript(base, code string) string {
	return fill(runScript, base, code)
}

func fill(script, base, code string) string {
	return strings.NewReplacer("@BASE@", base, "@CODE@", code).Replace(script)
}

const archCase = `case "$(uname -m)" in
	x86_64 | amd64) arch=x64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*)
		echo "There is no NeoDesk package for $(uname -m)." >&2
		exit 1
		;;
esac
`

const installScript = `#!/bin/sh
# Installs NeoDesk and joins it to @BASE@ with an invite.
# The script works as long as the invite does.
set -eu

BASE='@BASE@'
CODE='@CODE@'
APP='@APP@'
APP_QUERY='@APP_QUERY@'

os_name=$(uname -s)
case "$os_name" in
	Darwin)
		` + archCase + `
		dir=$(mktemp -d)
		mnt="$dir/mnt"
		dmg="$dir/neodesk.dmg"
		mounted=""
		cleanup() {
			if [ -n "$mounted" ]; then
				hdiutil detach -quiet "$mnt" >/dev/null 2>&1 || hdiutil detach -force -quiet "$mnt" >/dev/null 2>&1 || true
			fi
			rm -rf "$dir"
		}
		trap cleanup EXIT
		mkdir -p "$mnt"
		echo "Downloading NeoDesk..."
		curl -fsSL -o "$dmg" "$BASE/api/onboard/public/$CODE/download?os=macos&arch=$arch&format=dmg$APP_QUERY"
		echo "Installing NeoDesk..."
		hdiutil attach -nobrowse -quiet -mountpoint "$mnt" "$dmg"
		mounted=1
		if [ -d "$mnt/NeoDesk Companion.app" ]; then
			bundle="NeoDesk Companion.app"
		elif [ -d "$mnt/NeoDesk.app" ]; then
			bundle="NeoDesk.app"
		else
			echo "The disk image has no NeoDesk app." >&2
			exit 1
		fi
		dest="/Applications/$bundle"
		rm -rf "$dest"
		if command -v ditto >/dev/null 2>&1; then
			ditto "$mnt/$bundle" "$dest"
		else
			cp -Rp "$mnt/$bundle" "$dest"
		fi
		hdiutil detach -quiet "$mnt" >/dev/null 2>&1 || hdiutil detach -force -quiet "$mnt" >/dev/null 2>&1 || true
		mounted=""
		app_name="${bundle%.app}"
		bin="$dest/Contents/MacOS/$app_name"
		if [ ! -x "$bin" ]; then
			bin=$(find "$dest/Contents/MacOS" -maxdepth 1 -type f -perm -u+x | head -n 1)
		fi
		if [ -z "$bin" ]; then
			echo "The app has no NeoDesk program." >&2
			exit 1
		fi
		echo "Joining $BASE..."
		"$bin" --join "$BASE/join/$CODE"
		exit 0
		;;
	Linux)
		;;
	*)
		echo "There is no NeoDesk installer for $os_name." >&2
		exit 1
		;;
esac

if [ "$(id -u)" != "0" ]; then
	if [ "$APP" = "desktop" ]; then
		echo "Run this as root: curl -fsSL '$BASE/join/$CODE/install.sh?app=desktop' | sudo sh" >&2
	else
		echo "Run this as root: curl -fsSL '$BASE/join/$CODE/install.sh' | sudo sh" >&2
	fi
	exit 1
fi

` + archCase + `
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
chmod 755 "$dir"

if [ "$APP" != "desktop" ] && curl -fsSL -o "$dir/package.tar.gz" "$BASE/api/onboard/public/$CODE/download?os=linux&arch=$arch&format=tar.gz"; then
	if mkdir -p "$dir/extract" >/dev/null 2>&1 && tar -xzf "$dir/package.tar.gz" -C "$dir/extract" >/dev/null 2>&1 && [ -d "$dir/extract/root/usr" ]; then
		echo "Installing NeoDesk Companion..."
		cp -a "$dir/extract/root/." /
		if command -v systemctl >/dev/null 2>&1; then
			systemctl daemon-reload && systemctl enable --now neodesk.service || true
		fi
		echo "Joining $BASE..."
		neodesk --join "$BASE/join/$CODE"
		exit 0
	fi
fi

if command -v apt-get >/dev/null 2>&1; then
	format=deb
elif command -v dnf >/dev/null 2>&1 || command -v zypper >/dev/null 2>&1 || command -v yum >/dev/null 2>&1; then
	format=rpm
else
	echo "This system has no apt-get, dnf, zypper or yum to install NeoDesk with." >&2
	exit 1
fi

package="$dir/neodesk.$format"
echo "Downloading NeoDesk..."
curl -fsSL -o "$package" "$BASE/api/onboard/public/$CODE/download?os=linux&arch=$arch&format=$format$APP_QUERY"

echo "Installing NeoDesk..."
# The offered package is installed whatever version is there: the builds
# after a release candidate count as older than it (1.5.0~rc.6 comes
# before 1.5.0), and the same version is installed again.
case "$format" in
	deb) DEBIAN_FRONTEND=noninteractive apt-get install -y --reinstall --allow-downgrades "$package" ;;
	rpm)
		want=$(rpm -qp --qf '%{NAME}-%{VERSION}-%{RELEASE}' "$package")
		name=$(rpm -qp --qf '%{NAME}' "$package")
		installed() { rpm -q --qf '%{NAME}-%{VERSION}-%{RELEASE}' "$name" 2>/dev/null || true; }
		if command -v zypper >/dev/null 2>&1 && ! command -v dnf >/dev/null 2>&1; then
			zypper --non-interactive install --allow-unsigned-rpm --oldpackage --force "$package"
		else
			tool=yum
			if command -v dnf >/dev/null 2>&1; then
				tool=dnf
			fi
			if [ "$(installed)" = "$want" ]; then
				"$tool" reinstall -y "$package"
			else
				"$tool" install -y "$package"
				if [ "$(installed)" != "$want" ]; then
					"$tool" downgrade -y "$package"
				fi
			fi
		fi
		;;
esac

echo "Joining $BASE..."
neodesk --join "$BASE/join/$CODE"
`

const windowsInstallScript = `$ErrorActionPreference = 'Stop'
$arch = 'x64'
try {
	if ([System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString() -eq 'Arm64') {
		$arch = 'arm64'
	}
} catch {
	if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64' -or $env:PROCESSOR_ARCHITEW6432 -eq 'ARM64') {
		$arch = 'arm64'
	}
}
$base = @BASE@
$code = @CODE@
$fileName = @FILE@
$url = "$base/api/onboard/public/$code/download?os=windows&arch=$arch&format=exe@APP_QUERY@"
$out = Join-Path $env:TEMP $fileName
Invoke-WebRequest -Uri $url -OutFile $out -UseBasicParsing
Start-Process -FilePath $out
`

const runScript = `#!/bin/sh
# Starts quick support with NeoDesk Companion for @BASE@. Nothing is
# installed: the app runs from a folder in your cache and asks you before
# anyone sees your screen.
set -eu

BASE='@BASE@'
CODE='@CODE@'

` + archCase + `
dir="${XDG_CACHE_HOME:-$HOME/.cache}/neodesk-quick-support"
rm -rf "$dir"
mkdir -p "$dir"
echo "Downloading NeoDesk Companion..."
curl -fsSL -o "$dir/package.tar.gz" "$BASE/api/onboard/public/$CODE/download?os=linux&arch=$arch&format=tar.gz"
tar -xzf "$dir/package.tar.gz" -C "$dir"
rm -f "$dir/package.tar.gz"
app="$dir/neodesk"
if [ ! -x "$app" ]; then
	app=$(find "$dir" -type f -name neodesk -perm -u+x | head -n 1)
fi
if [ -z "$app" ]; then
	echo "The package has no NeoDesk program." >&2
	exit 1
fi
exec "$app" --join "$BASE/s/$CODE"
`
