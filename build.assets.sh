#!/bin/bash
set -euo pipefail

COMMON_LDFLAGS="-s -w"

SDK_TARGETS=(
  "windows 386 i686-w64-mingw32-gcc"
  "linux 386 gcc"
)

build_target() {
  local target="$1" os arch variant arch_tag ext="" ldflags="$COMMON_LDFLAGS"
  IFS=/ read -r os arch variant <<< "$target"
  local -a go_env=(CGO_ENABLED=0 "GOOS=$os" "GOARCH=$arch")
  arch_tag="$arch"
  case "$variant" in
    5|6|7)
      go_env+=("GOARM=$variant")
      arch_tag="arm_v$variant"
      ldflags+=" -X github.com/mcmy/nps2/lib/install.BuildTarget=v$variant"
      ;;
    softfloat)
      go_env+=(GOMIPS=softfloat)
      arch_tag="${arch}_softfloat"
      ldflags+=" -X github.com/mcmy/nps2/lib/install.BuildTarget=softfloat"
      ;;
    '') ;;
    *) echo "Unknown target variant: $target" >&2; return 1 ;;
  esac
  if [[ "$os" == windows ]]; then ext=.exe; fi
  local prefix="${os}_${arch_tag}"
  echo "Building $target"
  env "${go_env[@]}" go build -trimpath -ldflags "$ldflags" -o "npc$ext" ./cmd/npc/npc.go
  tar -czf "${prefix}_client.tar.gz" "npc$ext" conf/npc.conf conf/multi_account.conf
  rm -f "npc$ext"
  env "${go_env[@]}" go build -trimpath -ldflags "$ldflags" -o "nps$ext" ./cmd/nps/nps.go
  tar -czf "${prefix}_server.tar.gz" "nps$ext" conf/nps.conf web/static
  rm -f "nps$ext"
}

build_sdk() {
  sudo apt-get update
  sudo apt-get install -y --no-install-recommends gcc-mingw-w64-i686 gcc-multilib
  local target os arch cc folder ext
  local -a folders=()
  for target in "${SDK_TARGETS[@]}"; do
    read -r os arch cc <<< "$target"
    folder="sdk_${os}_${arch}"
    folders+=("$folder")
    mkdir -p "$folder"
    if [[ "$os" == windows ]]; then ext=dll; else ext=so; fi
    CGO_ENABLED=1 GOOS="$os" GOARCH="$arch" CC="$cc" \
      go build -tags sdk -trimpath -buildmode=c-shared -ldflags "$COMMON_LDFLAGS" \
      -o "$folder/npc_sdk.$ext" cmd/npc/sdk.go
  done
  tar -czf npc_sdk.tar.gz "${folders[@]}"
  rm -rf -- "${folders[@]}"
}

if [[ $# == 0 ]]; then
  targets=$(jq -r '.archives[].targets | split(" ")[] | select(. != "sdk")' .github/release-targets.json)
  build_sdk
  while read -r target; do build_target "$target"; done <<< "$targets"
elif [[ "$1" == sdk && $# == 1 ]]; then
  build_sdk
else
  for target in "$@"; do build_target "$target"; done
fi
