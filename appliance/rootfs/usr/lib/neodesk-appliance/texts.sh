# shellcheck shell=bash
# Loads appliance.console.* strings from neodesk local texts in the saved
# default language (falling back to English for scripts not supported by the
# Linux console Uni2 font).

CONSOLE_LANGUAGES=cs,da,de,en,es,fi,fr,hu,id,it,nb,nl,pl,pt,ro,sv,tr,uk
TEXTS_CLI=${NEODESK_APPLIANCE_CLI:-/usr/local/bin/neodesk}

declare -gA TEXTS=()

load_texts() {
	local key text
	TEXTS=()
	local env_file=${NEODESK_ENV_FILE:-${ENV_FILE:-/etc/neodesk/neodesk.env}}
	while IFS=$'\t' read -r key text; do
		[ -n "$key" ] && TEXTS[$key]=$text
	done < <(NEODESK_ENV_FILE="$env_file" "$TEXTS_CLI" local texts --within "$CONSOLE_LANGUAGES" appliance.console 2>/dev/null)
}

# t KEY ENGLISH [NAME=VALUE...]: looks up KEY (falling back to ENGLISH) and
# substitutes {NAME} placeholders.
t() {
	local text=${TEXTS[$1]:-$2} kv
	shift 2
	for kv in "$@"; do
		text=${text//"{${kv%%=*}}"/"${kv#*=}"}
	done
	printf '%s' "$text"
}
