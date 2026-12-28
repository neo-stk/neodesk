package onboard

import "strings"

// The install and run scripts of a code. base is the console's address
// (Console.Base: a scheme, a host name or address and a port, nothing a
// shell reads as code) and code a normalized code, so both go into single
// quotes as they are, and so do the key and the API address of a JoinServer. app
// is normalized to "desktop" or "companion".

// InstallScript installs NeoDesk for an invite and joins the server with
// --join <link>: on Linux NeoDesk Desktop from its package, on macOS NeoDesk
// Companion (falling back to Desktop).
func InstallScript(base, code string) string {
	return InstallScriptForApp(base, code, "", JoinServer{})
}

// InstallScriptForApp is InstallScript for an app: "desktop" installs NeoDesk
// Desktop on macOS too. server is what the join names beside the link.
func InstallScriptForApp(base, code, app string, server JoinServer) string {
	scriptApp := "companion"
	appQuery := ""
	if app == "desktop" {
		scriptApp = "desktop"
		appQuery = "&app=desktop"
	}
	return strings.NewReplacer(
		"@BASE@", base,
		"@CODE@", code,
		"@KEY@", server.Key,
		"@API@", server.API,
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
KEY='@KEY@'
API='@API@'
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
		elif [ -d "$mnt/NeoDesk Desktop.app" ]; then
			bundle="NeoDesk Desktop.app"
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
		"$bin" --join "$BASE/join/$CODE" ${KEY:+--key "$KEY"} ${API:+--api "$API"}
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

# The system's folders belong to root.
system_folders() {
	folders="/ /usr /usr/bin /usr/lib /usr/share /usr/share/applications /usr/share/fonts /usr/share/fonts/truetype
		/usr/share/icons /usr/share/icons/hicolor /usr/share/icons/hicolor/256x256 /usr/share/icons/hicolor/256x256/apps
		/usr/share/icons/hicolor/scalable /usr/share/icons/hicolor/scalable/apps /usr/share/polkit-1 /usr/share/polkit-1/actions"
	files="/usr/bin/neodesk /usr/share/applications/neodesk.desktop /usr/share/applications/neodesk-link.desktop
		/usr/share/icons/hicolor/256x256/apps/neodesk.png /usr/share/icons/hicolor/scalable/apps/neodesk.svg"
	own="/usr/share/neodesk /usr/lib/neodesk /usr/share/fonts/truetype/neodesk"
	find $folders $files -maxdepth 0 ! -user root -exec chown -h root:root {} + || true
	find $own ! -user root -exec chown -h root:root {} + || true
	if command -v restorecon; then
		find $folders $files -maxdepth 0 -exec restorecon -F {} + || true
		find $own -exec restorecon -F {} + || true
	fi
}
system_folders >/dev/null 2>&1

` + archCase + `
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
chmod 755 "$dir"

# apt_lists fetches the package lists: a new computer has none. It may also
# still be busy with its first updates, so this waits up to five minutes for
# the lists, and apt_wait makes apt-get wait as long for the packages.
apt_wait="-o DPkg::Lock::Timeout=300"
apt_lists() {
	tries=0
	while [ "$tries" -lt 60 ]; do
		LC_ALL=C apt-get update >"$dir/update" 2>&1 || true
		grep -q "Could not get lock" "$dir/update" || break
		tries=$((tries + 1))
		sleep 5
	done
}
# Sources that don't answer are the likely reason when an install fails, and
# only the update names them
apt_problems() { grep "^[EW]:" "$dir/update" | tail -n 3; }

# NeoDesk Headless is a program in /usr/bin. It stays as it is and joins: its
# package manager goes on updating it.
if [ -f /usr/bin/neodesk ] && [ ! -L /usr/bin/neodesk ]; then
	echo "NeoDesk Headless is already installed on this computer. It stays, and NeoDesk Desktop is not installed."
	echo "Joining $BASE..."
	/usr/bin/neodesk --join "$BASE/join/$CODE" ${KEY:+--key "$KEY"} ${API:+--api "$API"} </dev/null
	exit 0
fi

if command -v apt-get >/dev/null 2>&1; then
	format=deb
elif command -v zypper >/dev/null 2>&1 && { grep -qi "^ID.*suse" /etc/os-release 2>/dev/null || ! command -v dnf >/dev/null 2>&1; }; then
	# openSUSE has a package of its own: its libraries have other names
	format=suse.rpm
elif command -v dnf >/dev/null 2>&1 || command -v yum >/dev/null 2>&1; then
	format=rpm
elif [ -x /usr/share/neodesk/neodesk ]; then
	echo "NeoDesk is already installed on this computer. It stays as it is: there is no NeoDesk package for this system to update it with."
	echo "Joining $BASE..."
	/usr/share/neodesk/neodesk --join "$BASE/join/$CODE" ${KEY:+--key "$KEY"} ${API:+--api "$API"} </dev/null
	exit 0
else
	echo "NeoDesk was not installed: this needs apt-get, dnf, yum or zypper, and this system has none of them." >&2
	exit 1
fi

package="$dir/neodesk.$format"
echo "Downloading NeoDesk..."
curl -fsSL -o "$package" "$BASE/api/onboard/public/$CODE/download?os=linux&arch=$arch&format=$format$APP_QUERY"

# owned: the package manager has NeoDesk's files, by name. The line used to
# unpack an archive here, whose files no package owns.
owned() { dpkg-query -L neodesk 2>/dev/null || rpm -ql neodesk 2>/dev/null; }
unpacked=""
if [ -e /usr/share/neodesk/neodesk ] && ! owned | grep -qx /usr/share/neodesk/neodesk; then
	unpacked=1
fi

echo "Installing NeoDesk..."
# The offered package is installed whatever version is there: the builds
# after a release candidate count as older than it (1.5.0~rc.6 comes
# before 1.5.0), and the same version is installed again.
case "$format" in
	deb)
		apt_lists </dev/null
		DEBIAN_FRONTEND=noninteractive apt-get install -y --reinstall --allow-downgrades $apt_wait "$package" </dev/null || {
			code=$?
			apt_problems >&2
			exit "$code"
		}
		;;
	suse.rpm) zypper --non-interactive install --allow-unsigned-rpm --oldpackage --force "$package" </dev/null ;;
	rpm)
		want=$(rpm -qp --qf '%{NAME}-%{VERSION}-%{RELEASE}' "$package")
		name=$(rpm -qp --qf '%{NAME}' "$package")
		installed() { rpm -q --qf '%{NAME}-%{VERSION}-%{RELEASE}' "$name" 2>/dev/null || true; }
		tool=yum
		if command -v dnf >/dev/null 2>&1; then
			tool=dnf
		fi
		if [ "$(installed)" = "$want" ]; then
			"$tool" reinstall -y "$package" </dev/null
		else
			"$tool" install -y "$package" </dev/null
			if [ "$(installed)" != "$want" ]; then
				"$tool" downgrade -y "$package" </dev/null
			fi
		fi
		;;
esac

if [ -n "$unpacked" ]; then
	# What the package doesn't have goes, and the service starts anew: the
	# old program may still run
	if owned >"$dir/owned" && [ -s "$dir/owned" ]; then
		find /usr/share/neodesk /usr/lib/neodesk ! -type d 2>/dev/null | grep -vxFf "$dir/owned" | while read -r old; do rm -f "$old"; done
	fi
	systemctl restart neodesk.service >/dev/null 2>&1 || true
fi

echo "Joining $BASE..."
neodesk --join "$BASE/join/$CODE" ${KEY:+--key "$KEY"} ${API:+--api "$API"} </dev/null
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
