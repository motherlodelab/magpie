#!/bin/sh
set -eu

out_dir="${1:-completions}"
mkdir -p "$out_dir"

tmp_bin="$(mktemp)"
cleanup() {
	rm -f "$tmp_bin"
}
trap cleanup EXIT

CGO_ENABLED=0 go build -o "$tmp_bin" ./cmd/magpie

"$tmp_bin" completion bash > "${out_dir}/magpie.bash"
"$tmp_bin" completion zsh > "${out_dir}/_magpie"
"$tmp_bin" completion fish > "${out_dir}/magpie.fish"
