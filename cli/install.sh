#!/bin/sh
#
# Installs wgc, the WunderGraph Cosmo CLI, from its GitHub release.
#
#   curl -fsSL https://raw.githubusercontent.com/wundergraph/cosmo/main/cli/install.sh | sh
#   curl -fsSL https://raw.githubusercontent.com/wundergraph/cosmo/main/cli/install.sh | sh -s -- --version 0.140.0
#
# Run it with --help to see every option.

set -eu

# Tests point these at a local server.
releases_url=${WGC_RELEASES_URL:-https://github.com/wundergraph/cosmo/releases/download}
latest_url=${WGC_LATEST_URL:-https://raw.githubusercontent.com/wundergraph/cosmo/wgc-releases/latest}

tmp_dir=
staged_binary=

usage() {
  cat <<'EOF'
Installs wgc, the WunderGraph Cosmo CLI.

Usage: install.sh [options]

Options:
  --version <version>    wgc version to install, e.g. 0.140.0 (default: latest)
  --arch <x64|arm64>     CPU architecture of the binary (default: this machine's)
  --install-dir <dir>    Directory to install wgc into
                         (default: /usr/local/bin as root, ~/.local/bin otherwise)
  -h, --help             Show this help

Environment variables:
  WGC_VERSION            Same as --version
  WGC_INSTALL_DIR        Same as --install-dir
EOF
}

say() {
  printf '%s\n' "$1"
}

fail() {
  printf 'error: %s\n' "$1" >&2
  exit 1
}

usage_error() {
  printf 'error: %s\n\n' "$1" >&2
  usage >&2
  exit 2
}

cleanup() {
  if [ -n "$tmp_dir" ]; then rm -rf "$tmp_dir"; fi
  if [ -n "$staged_binary" ]; then rm -f "$staged_binary"; fi
}

# Prints the release asset name of a CPU architecture, as `uname -m` or a user writes it.
arch_name() {
  case $1 in
    x64 | x86_64 | amd64) echo x64 ;;
    arm64 | aarch64) echo arm64 ;;
    *) return 1 ;;
  esac
}

# Checks if version is release semver format, e.g. `123.3.2`, other versions such
# as `123.3.2-alpha` are rejected
is_release_version() {
  case $1 in
    '' | *[!0-9.]*) return 1 ;;
  esac
  printf '%s\n' "$1" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$'
}

# Prints operating system based on auto-detection, no win support (yet)
detect_os() {
  kernel=$(uname -s)
  case $kernel in
    Linux) echo linux ;;
    Darwin) echo darwin ;;
    MINGW* | MSYS* | CYGWIN*) fail "this script does not support Windows" ;;
    *) fail "wgc has no binary for $kernel" ;;
  esac
}

# Prints architecture for the binary
detect_arch() {
  machine=$(uname -m)
  arch=$(arch_name "$machine") || fail "wgc has no binary for the $machine architecture"
  # A shell running under Rosetta reports x86_64 on Apple silicon. Install the native binary instead.
  if [ "$1" = darwin ] && [ "$arch" = x64 ] && [ "$(sysctl -n sysctl.proc_translated 2>/dev/null || true)" = 1 ]; then
    arch=arm64
  fi
  echo "$arch"
}

# Pulls & prints latest version from a remote file, validates that it has release semver format
latest_version() {
  body=$(curl --fail --silent --show-error --location --retry 3 "$latest_url") ||
    fail "could not read the latest wgc version from $latest_url"
  version=$(printf '%s' "$body" | tr -d '[:space:]')
  is_release_version "$version" || fail "$latest_url holds '$version' instead of a wgc version"
  echo "$version"
}

# Downloads and unpacks the wgc binary of $version for $platform into $tmp_dir/wgc. Exits with
# a message naming the version and platform when the release has no such binary.
download_wgc() {
  url=$releases_url/wgc@$version/wgc-$platform.gz
  say "Downloading wgc $version for $platform"
  # shows curl's progress bar only when stderr is a terminal, keeping it out of CI logs and files
  if [ -t 2 ]; then progress=--progress-bar; else progress=--silent; fi
  status=$(curl "$progress" --show-error --location --retry 3 --output "$tmp_dir/wgc.gz" --write-out '%{http_code}' "$url") ||
    fail "could not download $url"
  case $status in
    200) ;;
    404) fail "wgc $version has no $platform binary at $url. Check that the version exists. Releases published before this script name their binaries differently and cannot be installed with it." ;;
    *) fail "downloading $url failed with HTTP status $status" ;;
  esac
  gzip -dc "$tmp_dir/wgc.gz" >"$tmp_dir/wgc" 2>/dev/null || fail "the downloaded wgc $version archive is corrupted. Run the script again."
  chmod 755 "$tmp_dir/wgc"
}

# Staging the binary next to its destination makes the final mv an atomic rename,
# so an interrupted run leaves the installed wgc as it was.
install_wgc() {
  staged_binary=$install_dir/.wgc.$$.tmp
  cp "$tmp_dir/wgc" "$staged_binary"
  chmod 755 "$staged_binary"
  mv -f "$staged_binary" "$install_dir/wgc"
  staged_binary=
  say "Installed wgc $version to $install_dir/wgc"
}

# Makes sure the installed wgc is the one that runs: adds $install_dir to PATH on GitHub
# Actions, otherwise prints how to add it to PATH or warns about another wgc earlier on PATH.
report_path() {
  # GitHub Actions puts directories from $GITHUB_PATH first on PATH in the next steps of the job.
  if [ -n "${GITHUB_PATH:-}" ]; then
    say "$install_dir" >>"$GITHUB_PATH"
    say "Added $install_dir to PATH for the next steps of this job"
    return
  fi

  case ":$PATH:" in
    *":$install_dir:"*)
      current_wgc=$(command -v wgc 2>/dev/null || true)
      if [ "$current_wgc" != "$install_dir/wgc" ]; then
        printf '\nWarning: wgc currently runs %s, which comes earlier on your PATH.\n' "$current_wgc"
        printf 'Remove it or move %s ahead of it on your PATH.\n' "$install_dir"
      fi
      ;;
    *)
      path_entry=$install_dir
      if [ -n "${HOME:-}" ]; then
        case $install_dir in
          "$HOME"/*) path_entry="\$HOME${install_dir#"$HOME"}" ;;
        esac
      fi
      printf '\n%s is not on your PATH. To use wgc, add this to your shell profile (~/.zshrc, ~/.bashrc):\n\n' "$install_dir"
      # shellcheck disable=SC2016 # the user's shell expands $PATH, so it is printed as is
      printf '  export PATH="%s:$PATH"\n' "$path_entry"
      ;;
  esac
}

main() {
  version=${WGC_VERSION:-latest}
  install_dir=${WGC_INSTALL_DIR:-}
  arch=

  # process flags
  while [ $# -gt 0 ]; do
    case $1 in
      --version | --arch | --install-dir)
        [ $# -ge 2 ] || usage_error "$1 needs a value"
        # set flag value in $2 to variable
        case $1 in
          --version) version=$2 ;;
          --arch) arch=$2 ;;
          --install-dir) install_dir=$2 ;;
        esac
        # drop current option stored in $1 (`--flag <value>`) so next argument is moved to $1
        shift 2
        ;;
      --version=*) version=${1#*=} && shift ;;
      --arch=*) arch=${1#*=} && shift ;;
      --install-dir=*) install_dir=${1#*=} && shift ;;
      -h | --help)
        usage
        exit 0
        ;;
      *) usage_error "unknown option '$1'" ;;
    esac
  done

  version=${version#v}
  if [ "$version" != latest ] && ! is_release_version "$version"; then
    usage_error "--version must be a version like 0.140.0 or 'latest', got '$version'"
  fi
  if [ -n "$arch" ]; then
    requested_arch=$arch
    arch=$(arch_name "$requested_arch") || usage_error "--arch must be x64 or arm64, got '$requested_arch'"
  fi
  # set installation directory if it was not provided via option `--install-dir`/ `WGC_INSTALL_DIR`
  if [ -z "$install_dir" ]; then
    # detect root user, else use home directory default location
    if [ "$(id -u)" -eq 0 ]; then install_dir=/usr/local/bin; else install_dir=${HOME:?HOME is not set}/.local/bin; fi
  fi

  command -v curl >/dev/null 2>&1 || fail "curl is required to download wgc"
  command -v gzip >/dev/null 2>&1 || fail "gzip is required to unpack wgc"

  os=$(detect_os)
  if [ -z "$arch" ]; then arch=$(detect_arch "$os"); fi
  platform=$os-$arch

  if [ "$version" = latest ]; then
    version=$(latest_version)
  fi

  mkdir -p "$install_dir" 2>/dev/null || fail "could not create $install_dir. Choose another directory with --install-dir."
  install_dir=$(CDPATH='' cd -- "$install_dir" && pwd)
  [ -w "$install_dir" ] || fail "$install_dir is not writable. Choose another directory with --install-dir."

  # set up triggers on exit events
  trap cleanup EXIT
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM

  tmp_dir=$(mktemp -d "${TMPDIR:-/tmp}/wgc-install.XXXXXX")
  download_wgc
  install_wgc
  report_path
}

main "$@"
