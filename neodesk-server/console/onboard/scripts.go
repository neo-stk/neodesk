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

# The Companion is an archive with the files of its Debian package, so the
# script does what the package does beside them. First the libraries: only
# those the system lacks, by its package manager.
companion_libraries() {
	if command -v apt-get >/dev/null 2>&1; then
		manager=apt-get
		apt_lists
		cat "$dir/update"
		# The Depends and Recommends of the package
		satisfy() {
			DEBIAN_FRONTEND=noninteractive apt-get satisfy -y --no-install-recommends $apt_wait "$1"
		}
		satisfy "libgtk-3-0t64 | libgtk-3-0, libxcb-randr0, libxcb-shape0, libxcb-shm0, libxcb-xfixes0, libxdo3 | libxdo4, libxfixes3, libxtst6, libasound2t64 | libasound2, libpulse0, libsystemd0, libva2, libva-drm2, libva-x11-2, libgstreamer-plugins-base1.0-0, gstreamer1.0-pipewire, libxkbcommon-x11-0" || {
			apt_problems
			return 1
		}
		satisfy "libayatana-appindicator3-1, libdrm2, libegl1, libgles2" || true
		return 0
	fi
	if command -v dnf >/dev/null 2>&1; then
		manager=dnf
	elif command -v yum >/dev/null 2>&1; then
		manager=yum
	elif command -v zypper >/dev/null 2>&1; then
		manager=zypper
	else
		return 0
	fi
	# An rpm package provides its libraries by their file names, which are
	# the same on every system; the packages' names are not.
	lacks() { ! rpm -q --whatprovides "$1" >/dev/null 2>&1; }
	rpm_install() {
		if [ "$manager" = "zypper" ]; then
			ZYPP_LOCK_TIMEOUT=300 zypper --non-interactive install --no-recommends "$@"
		else
			"$manager" install -y --setopt=install_weak_deps=False "$@"
		fi
	}
	set --
	for lib in libgtk-3.so.0 libxcb-randr.so.0 libxcb-shm.so.0 libXfixes.so.3 libXtst.so.6 libasound.so.2 libpulse-simple.so.0 \
		libva.so.2 libva-drm.so.2 libva-x11.so.2 libgstapp-1.0.so.0 libgstvideo-1.0.so.0 libgstallocators-1.0.so.0 libxkbcommon-x11.so.0; do
		if lacks "$lib()(64bit)"; then set -- "$@" "$lib()(64bit)"; fi
	done
	if [ $# -gt 0 ]; then
		# zypper also ends with a code when it only recommends a restart
		rpm_install "$@" || true
		for lib in "$@"; do
			if lacks "$lib"; then return 1; fi
		done
	fi
	# Not every system has these: input on X11, the tray icon, the picture on Wayland
	for lib in "libxdo.so.3()(64bit)" "libxdo.so.4()(64bit)" "libayatana-appindicator3.so.1()(64bit)" "libdrm.so.2()(64bit)" \
		"libEGL.so.1()(64bit)" "libGLESv2.so.2()(64bit)" "gstreamer1(element-pipewiresrc)()(64bit)"; do
		if lacks "$lib"; then rpm_install "$lib" || true; fi
	done
}

if [ "$APP" != "desktop" ] && curl -fsSL -o "$dir/package.tar.gz" "$BASE/api/onboard/public/$CODE/download?os=linux&arch=$arch&format=tar.gz"; then
	root="$dir/extract/root"
	if mkdir -p "$dir/extract" >/dev/null 2>&1 && tar --no-same-owner -xzf "$dir/package.tar.gz" -C "$dir/extract" >/dev/null 2>&1 && [ -d "$root/usr" ]; then
		# NeoDesk that came another way stays as it is and joins: its package
		# manager goes on updating it. Headless is a program in /usr/bin.
		# Desktop's packages own the program the link there points to.
		here=""
		if [ -f /usr/bin/neodesk ] && [ ! -L /usr/bin/neodesk ]; then
			here="NeoDesk Headless"
			program=/usr/bin/neodesk
		elif dpkg-query -S /usr/share/neodesk/neodesk >/dev/null 2>&1 || rpm -qf /usr/share/neodesk/neodesk >/dev/null 2>&1 ||
			pacman -Qo /usr/share/neodesk/neodesk >/dev/null 2>&1; then
			here="NeoDesk Desktop"
			program=/usr/share/neodesk/neodesk
		fi
		if [ -n "$here" ]; then
			echo "$here is already installed on this computer. It stays, and NeoDesk Companion is not installed."
			echo "Joining $BASE..."
			"$program" --join "$BASE/join/$CODE" </dev/null
			exit 0
		fi

		# The archive's folders have to be folders here too
		other=$(find $folders -maxdepth 0 ! -type d 2>/dev/null | tr '\n' ' ')
		if [ -n "$other" ]; then
			echo "NeoDesk Companion was not installed: on this computer this is not a folder: ${other% }" >&2
			exit 1
		fi

		echo "Installing the libraries NeoDesk Companion needs..."
		manager=""
		problem=""
		if companion_libraries >"$dir/log" 2>&1 </dev/null; then
			lacking=$(ldd "$root/usr/share/neodesk/neodesk" "$root"/usr/share/neodesk/lib/*.so 2>/dev/null | sed -n 's/^[[:space:]]*\([^ ]*\) => not found.*/\1/p' | sort -u | tr '\n' ' ')
			if [ -n "$lacking" ] && [ -n "$manager" ]; then
				problem="$manager has no package for ${lacking% }"
			elif [ -n "$lacking" ]; then
				problem="there is no apt-get, dnf, yum or zypper to install the libraries it needs: ${lacking% }"
			fi
		else
			tail -n 5 "$dir/log" >&2
			problem="$manager could not install the libraries it needs"
		fi
		if [ -n "$problem" ]; then
			echo "NeoDesk Companion was not installed: $problem." >&2
			exit 1
		fi

		echo "Installing NeoDesk Companion..."
		umask 022
		systemd=""
		if [ -d /run/systemd/system ]; then
			systemd=1
			systemctl stop neodesk.service >/dev/null 2>&1 || true
		fi
		# The program may run: new files instead of writing into the old ones
		rm -rf $own $files
		cp -RP "$root/usr/." /usr/
		ln -sf /usr/share/neodesk/neodesk /usr/bin/neodesk
		if [ -n "$systemd" ]; then
			rm -f /etc/systemd/system/neodesk.service
			mkdir -p /usr/lib/systemd/system
			cp /usr/share/neodesk/files/systemd/neodesk.service /usr/lib/systemd/system/neodesk.service
			systemctl daemon-reload || true
			systemctl enable --quiet --now neodesk.service </dev/null || true
		else
			echo "This system does not run systemd, so nothing starts NeoDesk Companion's service here (neodesk --service, as root). Until something does, this computer is not online." >&2
		fi
		for refresh in update-desktop-database fc-cache "gtk-update-icon-cache -q -t -f /usr/share/icons/hicolor"; do
			$refresh >/dev/null 2>&1 || true
		done
		echo "Joining $BASE..."
		joined=0
		/usr/bin/neodesk --join "$BASE/join/$CODE" </dev/null || joined=$?
		if [ -n "$systemd" ] && ! systemctl is-active --quiet neodesk.service; then
			echo "NeoDesk Companion's service does not run, so this computer is not online. The reason is in: journalctl -u neodesk" >&2
		fi
		exit "$joined"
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
	deb)
		apt_lists </dev/null
		DEBIAN_FRONTEND=noninteractive apt-get install -y --reinstall --allow-downgrades $apt_wait "$package" </dev/null || {
			code=$?
			apt_problems >&2
			exit "$code"
		}
		;;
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
