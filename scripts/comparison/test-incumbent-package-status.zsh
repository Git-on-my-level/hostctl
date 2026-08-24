#!/bin/zsh
set -eu

root="$(mktemp -d)"
trap 'rm -rf -- "$root"' EXIT
mkdir -p "$root/bin"
cat > "$root/Brewfile" <<'EOF'
brew "git"
cask "zed"
EOF
cat > "$root/bin/brew" <<'EOF'
#!/bin/zsh
set -eu
case "$*" in
  'list --formula --versions') print 'git 2.52.0 2.51.1' ;;
  'list --cask --versions') print 'other-cask 1.0' ;;
  *) exit 2 ;;
esac
EOF
chmod +x "$root/bin/brew"

actual="$("${0:A:h}/incumbent-package-status.zsh" "$root/Brewfile" "$root/bin/brew")"
expected='{"references":[{"name":"git","authority_kind":"formula","state":"present"},{"name":"zed","authority_kind":"cask","state":"absent"}],"counts":{"total":2,"present":1,"absent":1}}'
[[ "$actual" == "$expected" ]] || {
  print -u2 "unexpected comparison projection"
  print -u2 -- "$actual"
  exit 1
}
