#!/bin/sh
# ServerDock installer (plan 0009, D2, D4, D12, D22). POSIX sh. What it does and why you can trust it: docs/install.md.
#   curl -fsSL --proto '=https' https://github.com/Docker-Hunterpedia/serverdock/releases/latest/download/install.sh | sudo sh
# With options, end the command with: | sudo sh -s -- [options]
# It downloads the release manifest and its signature, checks the signature with the keys stamped below,
# downloads the binary, checks its size and SHA-256 against the manifest, and runs that verified binary.
# Options: --version V  --yes  --install-docker  --reinstall  --downgrade-to V  --allow-below-floor
#          --skip-check NAME  --docker-group NAME  --base-url URL
set -eu
PATH=/usr/sbin:/usr/bin:/sbin:/bin
export PATH

# Stamped by the release build (internal/release/stampscript). A copy that was not stamped refuses to run.
SD_FLOOR='@@FLOOR@@'
SD_KEY_1='@@KEY_CURRENT@@'
SD_KEY_2='@@KEY_NEXT@@'

DEFAULT_BASE=https://github.com/Docker-Hunterpedia/serverdock/releases
END_MARK=END-OF-INSTALL-SH
DATA=/var/lib/serverdock
WRAPPER=/usr/local/bin/serverdock
UNIT=/etc/systemd/system/serverdock.service
# shellcheck disable=SC2016 # the backticks are text
UNIT_HEADER='# Written by `serverdock install`; replaced on every install.'
SEMVER='[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?'
STAGE=
PROTO='=https'
ARCH=
KEYID=
DOCKER_DONE=0
DOCKER_FILES="Docker's apt key and source (/etc/apt/keyrings/docker.asc, /etc/apt/sources.list.d/docker.sources)"
NL='
'

say() { printf '%s\n' "$*"; }
die() { printf 'install.sh: %s\n' "$*" >&2; exit 1; }
# refuse: a policy refusal. It always shows how to check this script first.
refuse() {
	printf 'install.sh: %s\nNothing was changed.\n' "$*" >&2
	printf '%s\n' "To check this installer before you run it (see docs/install.md):" \
		"  download install.sh, serverdock-release.txt and serverdock-release.txt.sig from the release" \
		"  openssl dgst -sha256 -verify /etc/serverdock/keys/<id>.pem -signature serverdock-release.txt.sig serverdock-release.txt" \
		"  (the key ids are in SECURITY.md); then check that sha256sum install.sh equals the install.sh line in the manifest" >&2
	exit 1
}
cleanup() {
	case $STAGE in /var/lib/.serverdock-install.??????) rm -rf -- "$STAGE" ;; esac
}
# matches REGEX VALUE: the whole value, one line, matches.
matches() {
	case $2 in *"$NL"*) return 1 ;; esac
	printf '%s\n' "$2" | grep -Eqx "$1"
}
# retired ID: ID is listed in keys/retired (spaces, tabs and CRs removed per line; the wrapper does the same).
retired() { tr -d ' \t\r' 2>/dev/null </etc/serverdock/keys/retired | grep -qxF "$1"; }
# vlt A B: true when version A is lower than version B (a pre-release is lower than its release).
vlt() {
	awk -v a="$1" -v b="$2" 'BEGIN {
		pa = (index(a, "-") > 0); pb = (index(b, "-") > 0)
		sub(/[-+].*/, "", a); sub(/[-+].*/, "", b)
		split(a, x, "."); split(b, y, ".")
		for (i = 1; i <= 3; i++) { if (x[i] + 0 < y[i] + 0) exit 0; if (x[i] + 0 > y[i] + 0) exit 1 }
		exit !(pa && !pb)
	}'
}
has_tty() { (exec </dev/tty) 2>/dev/null; }
ask() {
	printf '%s [y/N] ' "$1" >&2
	ans=
	read -r ans </dev/tty || ans=
	case $ans in y | Y | yes | Yes | YES) return 0 ;; esac
	return 1
}

# fetch URL DEST CAP SECONDS: https only (http only for a loopback --base-url), no redirect to http,
# never more than CAP bytes: head stops the stream (curl then fails), and the size is checked again here.
fetch() {
	rm -f -- "$2" "$STAGE/curl.rc"
	{
		curl --proto "$PROTO" --proto-redir '=https' --tlsv1.2 --location --max-redirs 5 --connect-timeout 20 --max-time "$4" \
			--max-filesize "$3" -fsS --url "$1" </dev/null 2>"$STAGE/curl.err"
		echo "$?" >"$STAGE/curl.rc"
	} | head -c "$(($3 + 1))" >"$2"
	if [ "$(cat "$STAGE/curl.rc")" != 0 ] && [ "$(wc -c <"$2")" -le "$3" ]; then
		sed 's/^/  curl: /' "$STAGE/curl.err" >&2
		rm -f -- "$2"
		return 1
	fi
	[ "$(wc -c <"$2")" -le "$3" ] || { rm -f -- "$2"; return 1; }
}

check_host() {
	case $SD_FLOOR in [0-9]*.[0-9]*.[0-9]*) ;; *) die "this copy of install.sh was not stamped by a release build, so it has no keys to check a release with and refuses to run. Use the install.sh of a release." ;; esac
	case $SD_KEY_1$SD_KEY_2 in "-----BEGIN PUBLIC KEY-----"*"-----BEGIN PUBLIC KEY-----"*) ;; *) die "this copy of install.sh has no release keys and refuses to run. Use the install.sh of a release." ;; esac
	[ "$(id -u)" -eq 0 ] || die "this must run as root. For example: curl --proto '=https' --tlsv1.2 -fsSL <url> | sudo sh -s -- [options]"
	[ "$(uname -s)" = Linux ] || die "ServerDock runs on Linux only."
	command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ] || die "systemd is not running here (ServerDock runs as a systemd service)."
	case $(uname -m) in x86_64) ARCH=amd64 ;; aarch64 | arm64) ARCH=arm64 ;; *) die "unsupported architecture $(uname -m): ServerDock has builds for x86_64 and aarch64." ;; esac
	command -v curl >/dev/null 2>&1 || die "curl is needed. Install it with: apt-get install curl ca-certificates"
	command -v openssl >/dev/null 2>&1 || die "openssl is needed to check the signature of the release. Install it with: apt-get install openssl"
	for t in timeout sha256sum mktemp awk sed grep wc install; do
		command -v "$t" >/dev/null 2>&1 || die "$t is needed and was not found."
	done
}

# installed_version prints the version of the installed binary when the wrapper (the only way root runs it)
# accepts it and answers within 10 seconds. Anything else means: no usable binary.
installed_version() {
	[ -f "$WRAPPER" ] && [ ! -L "$WRAPPER" ] && [ -x "$WRAPPER" ] || return 1
	# shellcheck disable=SC2016 # the backticks are text
	head -n 2 "$WRAPPER" | grep -qF 'Written by `serverdock install`' || return 1
	out=$(timeout 10 "$WRAPPER" version --json 2>/dev/null </dev/null) || return 1
	iv=$(printf '%s\n' "$out" | sed -n 's/^ *"version": *"\([0-9A-Za-z.+-]*\)",\{0,1\} *$/\1/p' | head -n 1)
	[ -n "$iv" ] || return 1
	return 0
}

# lifecycle_pending: DATA/lifecycle.json (the service user controls it) names the installed version as a target.
# Read only as a regular file, 64 KiB, 5 s. Any other kind of file there counts as pending (a repair).
lifecycle_pending() {
	lc=$DATA/lifecycle.json
	if [ ! -e "$lc" ] && [ ! -L "$lc" ]; then return 1; fi
	if [ ! -f "$lc" ] || [ -L "$lc" ]; then return 0; fi
	ivre=$(printf '%s\n' "$iv" | sed 's/[.+]/\\&/g')
	timeout 5 head -c 65536 "$lc" 2>/dev/null | grep -Eqs "\"to\" *: *\"$ivre\""
}

# survey says which case this is before anything changes: the fresh rule (no unit, no data directory, no
# user: the same rule as the Go side) and the complete-install rule (D5).
survey() {
	HAS_UNIT=no; HAS_DATA=no; HAS_USER=no; OURS=no; USABLE=no; COMPLETE=no
	if [ -e "$UNIT" ] || [ -L "$UNIT" ]; then HAS_UNIT=yes; fi
	if [ -e "$DATA" ] || [ -L "$DATA" ]; then HAS_DATA=yes; fi
	if id -u serverdock >/dev/null 2>&1; then HAS_USER=yes; fi
	if [ "$HAS_UNIT" = yes ] && [ -f "$UNIT" ] && [ ! -L "$UNIT" ] && [ "$(head -n 1 "$UNIT")" = "$UNIT_HEADER" ]; then OURS=yes; fi
	if installed_version; then USABLE=yes; fi
	if [ "$USABLE" = yes ] && [ "$OURS" = yes ] && timeout 5 systemctl is-enabled --quiet serverdock 2>/dev/null && timeout 5 systemctl is-active --quiet serverdock 2>/dev/null; then
		if ! lifecycle_pending; then COMPLETE=yes; fi
	fi
	if [ "$HAS_UNIT" = no ] && [ "$HAS_DATA" = no ] && [ "$HAS_USER" = no ]; then
		say "Host state: fresh (no unit file, no $DATA, no serverdock user)."
	else
		say "Host state: not fresh (unit file: $HAS_UNIT, $DATA: $HAS_DATA, serverdock user: $HAS_USER). An unfinished or existing install is repaired or upgraded, never started again from nothing."
	fi
	if [ "$USABLE" = yes ]; then
		if [ "$REINSTALL" -eq 1 ]; then
			refuse "ServerDock $iv is installed and its binary passes the check, so install.sh will not reinstall it. Repair it with: sudo serverdock upgrade --reinstall"
		fi
		if [ "$COMPLETE" = yes ]; then
			tok=
			if [ -f "$DATA/setup-token" ]; then tok=" The setup token is in a file: sudo cat $DATA/setup-token (docs/install.md)."; fi
			refuse "ServerDock $iv is installed and complete. Update it with: sudo serverdock upgrade (repair it with: sudo serverdock upgrade --reinstall).$tok"
		fi
		say "ServerDock $iv is installed but the install is not complete (the unit is not ours, or not enabled and running, or a lifecycle event is pending). Continuing as a repair."
	else
		say "No installed binary passes the check (the wrapper $WRAPPER refuses it, or there is none)."
	fi
}

make_stage() {
	STAGE=$(mktemp -d /var/lib/.serverdock-install.XXXXXX) || die "cannot create a staging directory under /var/lib"
	chmod 0700 "$STAGE"
	trap cleanup EXIT
	trap 'exit 130' INT
	trap 'exit 143' TERM
	trap 'exit 129' HUP
}

key_id() { openssl pkey -pubin -in "$1" -outform DER 2>/dev/null | sha256sum | cut -c1-16; }

verify_signature() {
	m=$STAGE/serverdock-release.txt
	s=$m.sig
	[ "$(wc -c <"$s")" -ge 8 ] || return 1
	i=0
	for pem in "$SD_KEY_1" "$SD_KEY_2"; do
		i=$((i + 1))
		printf '%s\n' "$pem" >"$STAGE/key$i.pem"
		# A key listed in /etc/serverdock/keys/retired never verifies a manifest (SEC L2).
		if retired "$(key_id "$STAGE/key$i.pem")"; then continue; fi
		if out=$(openssl dgst -sha256 -verify "$STAGE/key$i.pem" -signature "$s" "$m" 2>&1 </dev/null) && [ "$out" = "Verified OK" ]; then
			KEYID=$(key_id "$STAGE/key$i.pem")
			return 0
		fi
	done
	return 1
}

# check_manifest: exactly the strict format of internal/release (the signature is checked first).
check_manifest() {
	m=$STAGE/serverdock-release.txt
	[ "$(wc -c <"$m")" -le 16384 ] && [ -z "$(tail -c 1 "$m")" ] || return 1
	! LC_ALL=C grep -q '[^ -~]' "$m" || return 1
	awk '
	function bad() { failed = 1; exit 1 }
	/^ / || / $/ || /  / { bad() }
	NR == 1 { if ($0 != "serverdock-release-manifest 1") bad(); next }
	NR == 2 { if ($0 !~ /^version [0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$/) bad(); next }
	NR == 3 { if ($0 !~ /^floor [0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$/) bad(); next }
	{
		if (NF != 6 || $1 != "file") bad()
		idx = -1
		if ($2 == "serverdock-linux-amd64" && $3 == "linux" && $4 == "amd64") idx = 0
		if ($2 == "serverdock-linux-arm64" && $3 == "linux" && $4 == "arm64") idx = 1
		if ($2 == "install.sh" && $3 == "any" && $4 == "any") idx = 2
		if ($2 == "docker.asc" && $3 == "any" && $4 == "any") idx = 3
		if (idx <= last) bad()
		last = idx
		if ($5 !~ /^[1-9][0-9]*$/ || length($5) > 12) bad()
		if (length($6) != 64 || $6 !~ /^[0-9a-f]+$/) bad()
	}
	BEGIN { last = -1 }
	END { if (failed || NR < 4) exit 1 }' "$m"
}

# manifest_file NAME OS ARCH: prints "SIZE SHA256" of that line.
manifest_file() { sed -n "s/^file $1 $2 $3 \([0-9]*\) \([0-9a-f]*\)\$/\1 \2/p" "$STAGE/serverdock-release.txt"; }

download_and_verify() {
	if [ -n "$VERSION" ]; then DIR=$BASE/download/v$VERSION; else DIR=$BASE/latest/download; fi
	say "Downloading the signed manifest from $DIR ..."
	fetch "$DIR/serverdock-release.txt" "$STAGE/serverdock-release.txt" 16384 60 || refuse "could not download the release manifest."
	fetch "$DIR/serverdock-release.txt.sig" "$STAGE/serverdock-release.txt.sig" 80 60 || refuse "could not download the signature of the release manifest."
	verify_signature || refuse "the manifest's signature does not match the keys in this script. Nothing from this release was run."
	check_manifest || refuse "the manifest is signed but is not in the format this installer accepts."
	say "The manifest's signature is valid (key $KEYID)."
	ver=$(sed -n 's/^version //p' "$STAGE/serverdock-release.txt")
	mfloor=$(sed -n 's/^floor //p' "$STAGE/serverdock-release.txt")
	if vlt "$ver" "$mfloor"; then refuse "the manifest's floor $mfloor is above its version $ver."; fi
	if [ -n "$VERSION" ] && [ "$ver" != "$VERSION" ]; then refuse "you asked for version $VERSION and the signed manifest is for $ver."; fi
	if [ "$BELOW" -eq 0 ] && vlt "$ver" "$SD_FLOOR"; then
		refuse "version $ver is below the security floor $SD_FLOOR of this installer (older releases may have known flaws). --allow-below-floor accepts it and is recorded."
	fi
	line=$(manifest_file "serverdock-linux-$ARCH" linux "$ARCH")
	[ -n "$line" ] || refuse "this release has no build for linux $ARCH."
	SIZE=${line% *}; SHA=${line#* }
	# A usable installed binary must agree too: every verifier that can run must pass (D4).
	if [ "$USABLE" = yes ]; then
		set -- --manifest "$STAGE/serverdock-release.txt" --sig "$STAGE/serverdock-release.txt.sig" --version "$ver" --os linux --arch "$ARCH" \
			--file "serverdock-linux-$ARCH" --sha256 "$SHA"
		if [ "$BELOW" -eq 1 ]; then set -- "$@" --allow-below-floor; fi
		timeout 30 "$WRAPPER" verify-manifest "$@" </dev/null >/dev/null 2>"$STAGE/vm.err" ||
			refuse "the installed ServerDock does not accept this release: $(head -c 300 "$STAGE/vm.err")"
	fi
	# A size people can read (1 MB = 1,000,000 bytes); the byte count stays when awk is missing.
	mb=$(awk -v s="$SIZE" 'BEGIN { printf "%.1f MB", s / 1000000 }' 2>/dev/null) || mb=
	say "Downloading serverdock-linux-$ARCH (${mb:-$SIZE bytes}) ..."
	fetch "$DIR/serverdock-linux-$ARCH" "$STAGE/serverdock" "$SIZE" 1800 || refuse "could not download the binary."
	[ "$(wc -c <"$STAGE/serverdock")" -eq "$SIZE" ] || refuse "the downloaded binary has the wrong size."
	[ "$(sha256sum "$STAGE/serverdock" | cut -d' ' -f1)" = "$SHA" ] || refuse "the downloaded binary does not match the SHA-256 in the signed manifest."
	chmod 0700 "$STAGE/serverdock"
	RELVER=$ver
}

# install_docker writes the shipped docker.asc (checked against the signed manifest) and Docker's apt source, then installs Docker.
# docker_present: some Docker is already here (a command, a socket or a package).
docker_present() {
	command -v docker >/dev/null 2>&1 && return 0
	[ -e /var/run/docker.sock ] || [ -e /run/docker.sock ] && return 0
	command -v dpkg-query >/dev/null 2>&1 || return 1
	# shellcheck disable=SC2016 # the ${...} is dpkg-query's format, not ours
	for p in docker.io docker-ce docker-engine; do
		[ "$(dpkg-query -W -f='${db:Status-Status}' "$p" 2>/dev/null)" = installed ] && return 0
	done
	return 1
}

# install_docker writes the shipped docker.asc (checked against the signed manifest) and Docker's apt source, then
# installs Docker. If apt fails, the two files stay in place and the message names them.
install_docker() {
	[ -f /etc/os-release ] || die "cannot tell which distribution this is (no /etc/os-release); install Docker yourself: https://docs.docker.com/engine/install/"
	osid=$(sed -n 's/^ID=//p' /etc/os-release | head -n 1 | tr -d '"')
	code=$(sed -n 's/^VERSION_CODENAME=//p' /etc/os-release | head -n 1 | tr -d '"')
	case "$osid:$code" in
	debian:bookworm | debian:trixie | ubuntu:jammy | ubuntu:noble | ubuntu:resolute) ;;
	*) die "Docker is not installed by this script on $osid $code (supported: Debian 12 and 13, Ubuntu 22.04, 24.04 and 26.04). Install Docker yourself: https://docs.docker.com/engine/install/" ;;
	esac
	case $ARCH in amd64 | arm64) ;; *) die "no Docker package source for $ARCH." ;; esac
	dline=$(manifest_file docker.asc any any)
	[ -n "$dline" ] || die "this release has no docker.asc."
	dsize=${dline% *}; dsha=${dline#* }
	[ "$dsize" -le 65536 ] || die "docker.asc in this release is larger than 64 KiB."
	fetch "$DIR/docker.asc" "$STAGE/docker.asc" "$dsize" 60 || die "could not download docker.asc."
	[ "$(sha256sum "$STAGE/docker.asc" | cut -d' ' -f1)" = "$dsha" ] || die "docker.asc does not match the signed manifest."
	say "Installing Docker Engine from Docker's apt repository ($osid $code, $ARCH)."
	mkdir -p /etc/apt/keyrings /etc/apt/sources.list.d
	chmod 0755 /etc/apt/keyrings
	install -m 0644 "$STAGE/docker.asc" /etc/apt/keyrings/docker.asc
	printf '%s\n' "Types: deb" "URIs: https://download.docker.com/linux/$osid" "Suites: $code" "Components: stable" \
		"Architectures: $ARCH" "Signed-By: /etc/apt/keyrings/docker.asc" >"$STAGE/docker.sources"
	install -m 0644 "$STAGE/docker.sources" /etc/apt/sources.list.d/docker.sources
	DEBIAN_FRONTEND=noninteractive apt-get update </dev/null || die "apt-get update failed. Docker was not installed. ServerDock was not installed. $DOCKER_FILES were written and are left in place."
	DEBIAN_FRONTEND=noninteractive apt-get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin </dev/null ||
		die "apt-get could not install Docker. ServerDock was not installed. $DOCKER_FILES were written and are left in place."
	DOCKER_DONE=1
}

# usage prints fixed text only: it reads no file and nothing from the environment, and needs no root.
usage() {
	say "ServerDock installer. Run it on your server as a user who can use sudo:"
	say "  curl -fsSL --proto '=https' https://github.com/Docker-Hunterpedia/serverdock/releases/latest/download/install.sh | sudo sh"
	say "With options, end the command with: | sudo sh -s -- [options]"
	say ""
	say "Options:"
	say "  --version V            install version V (for example 0.1.0), not the latest"
	say "  --yes                  answer yes to the installer's own questions"
	say "  --install-docker       install Docker Engine from Docker's apt repository if it is missing"
	say "  --reinstall            install the same version again (a repair)"
	say "  --downgrade-to V       go back to version V"
	say "  --allow-below-floor    allow a version below this server's security floor"
	say "  --skip-check NAME      skip one pre-flight check, such as os (it is recorded)"
	say "  --docker-group NAME    the group that may use Docker's socket"
	say "  --base-url URL         download from another release location (https only)"
	say "  --help, -h             show this text and change nothing"
	say ""
	say "Requirements, what it does, and how to verify it first:"
	say "  https://serverdock.oday-bakkour.com/install/"
}

main() {
	VERSION=; INSTALL_DOCKER=0; REINSTALL=0; BELOW=0; BASE=$DEFAULT_BASE; SEEN_END=0; HELP=0
	n=$#
	while [ "$n" -gt 0 ]; do
		a=$1; shift; n=$((n - 1))
		case $a in
		--help | -h) HELP=1 ;;
		--yes) set -- "$@" --yes ;;
		--install-docker) INSTALL_DOCKER=1 ;;
		--reinstall) REINSTALL=1; set -- "$@" --reinstall ;;
		--allow-below-floor) BELOW=1; set -- "$@" --allow-below-floor ;;
		--version | --downgrade-to | --skip-check | --docker-group | --base-url)
			[ "$n" -ge 1 ] || die "$a needs a value"
			v=$1; shift; n=$((n - 1))
			case $a in
			--version) v=${v#v}; matches "$SEMVER" "$v" || die "--version must look like 0.1.0"; VERSION=$v ;;
			--downgrade-to) v=${v#v}; matches "$SEMVER" "$v" || die "--downgrade-to must look like 0.1.0"; set -- "$@" "$a" "$v" ;;
			--skip-check) matches '[a-z0-9][a-z0-9-]{0,31}' "$v" || die "--skip-check takes a check name such as os"; set -- "$@" "$a" "$v" ;;
			--docker-group) matches '[a-z_][a-z0-9_-]{0,31}' "$v" || die "--docker-group takes a group name"; set -- "$@" "$a" "$v" ;;
			--base-url) BASE=${v%/}
				if matches 'https://[A-Za-z0-9.-]+(:[0-9]{1,5})?(/[A-Za-z0-9._~%-]+)*' "$BASE"; then :
				elif matches 'http://(localhost|127\.0\.0\.1|\[::1\])(:[0-9]{1,5})?(/[A-Za-z0-9._~%-]+)*' "$BASE"; then PROTO='=https,http'
				else die "--base-url must be an https URL (http only for localhost)"; fi ;;
			esac ;;
		"$END_MARK") [ "$n" -eq 0 ] || die "unexpected text after the end of the script"; SEEN_END=1 ;;
		*) die "unknown option: $a (options: --version --yes --install-docker --reinstall --downgrade-to --allow-below-floor --skip-check --docker-group --base-url)" ;;
		esac
	done
	[ "$SEEN_END" -eq 1 ] || die "this script was cut off while it was downloaded, so nothing was run. Download it again."
	if [ "$HELP" -eq 1 ]; then usage; exit 0; fi
	check_host
	survey
	make_stage
	download_and_verify
	# Docker: the check runs first; exit 10 means Docker is missing or older than 25. Docker is offered only
	# when none is installed: an older one is never replaced (apt would swap the distribution's packages).
	rc=0
	"$STAGE/serverdock" install --check "$@" </dev/null || rc=$?
	if [ "$rc" -eq 10 ] && docker_present; then
		refuse "Docker is installed but older than 25, and install.sh will not replace Docker packages that are already there. To switch, remove the distribution's (for example: sudo apt-get remove docker.io containerd runc), then run this script again with --install-docker. See docs/install.md."
	fi
	if [ "$rc" -eq 10 ]; then
		if [ "$INSTALL_DOCKER" -eq 1 ]; then :
		elif has_tty && ask "Docker is not installed. Install Docker Engine now from Docker's own apt repository (docker-ce, containerd.io and the buildx and compose plugins; usually 1 to 2 minutes)?"; then :
		else die "Docker is not installed. Install it yourself (https://docs.docker.com/engine/install/) or run this script again with --install-docker. Nothing was installed."; fi
		install_docker
		rc=0
		"$STAGE/serverdock" install --check "$@" </dev/null || rc=$?
	fi
	if [ "$rc" -ne 0 ] && [ "$DOCKER_DONE" -eq 1 ]; then
		die "the pre-flight checks refused ($rc). ServerDock was not installed. Docker Engine was installed from Docker's apt repository (/etc/apt/keyrings/docker.asc, /etc/apt/sources.list.d/docker.sources)."
	fi
	[ "$rc" -eq 0 ] || die "the pre-flight checks refused ($rc). Nothing was installed."
	say "Installing ServerDock $RELVER ..."
	if has_tty; then exec </dev/tty; else exec </dev/null; fi
	exec "$STAGE/serverdock" install --stage "$STAGE" --manifest "$STAGE/serverdock-release.txt" --sig "$STAGE/serverdock-release.txt.sig" "$@"
}

main "$@" END-OF-INSTALL-SH
