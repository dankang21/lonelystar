#!/bin/bash
# Runs inside the Dockerfile. Puts the files to install into /pkg and builds /LonelyStar.spk.
set -euo pipefail
cd "$(dirname "$0")/.."
VERSION=$1
C=/pkg/chromium
INSTALLED=/var/packages/LonelyStar/target/chromium # where $C ends up on the NAS
mkdir -p $C/{lib,fonts,licenses} /pkg/ui/images

# 1. Chromium. DSM's glibc is too old for it, so the package brings all the libraries from
#    Debian, and the paths inside the binaries are changed to use only those.
BIN=/usr/lib/chromium/chromium-headless-shell
LOADER=/lib64/ld-linux-x86-64.so.2
LIBS=(
  $(ldd $BIN | awk '$3 ~ /^\// {print $3}')
  # opened by name at run time (certificate store, name resolution)
  /usr/lib/x86_64-linux-gnu/{libsoftokn3.so,libfreebl3.so,libfreeblpriv3.so,libnssckbi.so,libsqlite3.so.0,libnss_dns.so.2,libnss_files.so.2}
)
FONTS=(
  /usr/share/fonts/opentype/noto/NotoSansCJK-{Regular,Bold}.ttc
  /usr/share/fonts/truetype/noto/NotoColorEmoji.ttf
  /usr/share/fonts/truetype/liberation/*.ttf
)
cp $BIN $C/chromium
cp /usr/lib/chromium/{icudtl.dat,v8_context_snapshot.bin,headless_*.pak} $C/
for f in "${LIBS[@]}"; do cp -L "$f" $C/lib/; done
patchelf --force-rpath --set-rpath $INSTALLED/lib $C/lib/*
cp -L $LOADER $C/lib/
patchelf --set-interpreter $INSTALLED/lib/${LOADER##*/} --force-rpath --set-rpath $INSTALLED/lib $C/chromium
cp "${FONTS[@]}" $C/fonts/
cp spk/fonts.conf $C/
echo "$(dpkg-query -W -f '${Version}' chromium-headless-shell | sed 's/-.*//') $(date +%F)" >$C/VERSION

# 2. The daemon and the CGI program (the same executable)
(cd src && CGO_ENABLED=0 go vet . && CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /pkg/lonelystar .)
cp /pkg/lonelystar /pkg/ui/api.cgi

# 3. The DSM window
cp ui/app.js ui/index.html /pkg/ui/
sed "s/@VERSION@/$VERSION/" ui/config >/pkg/ui/config
for s in 16 24 32 48 64 72 256; do rsvg-convert -w $s -h $s spk/icon.svg -o /pkg/ui/images/icon_$s.png; done

# 4. Licenses. Find the Debian package of every file included above, and collect its copyright
#    file and the address of its source code. (The daemon contains Go's standard library.)
cp LICENSE /pkg/
{
  cat <<'EOF'
The binaries, libraries and fonts in this package were built by Debian from the
source packages below. Only their ELF rpath and interpreter were changed.

EOF
  for f in $BIN $LOADER "${LIBS[@]}" "${FONTS[@]}" "$(go env GOROOT)/src/fmt/print.go"; do
    dpkg -S "$(realpath "$f")"
  done | cut -d: -f1 | sort -u | while read -r p; do
    cp "/usr/share/doc/$p/copyright" "$C/licenses/$p"
    dpkg-query -W -f 'https://snapshot.debian.org/package/${source:Package}/${source:Version}/\n' "$p"
  done | sort -u
} >$C/licenses/SOURCES
cp -rL /usr/share/common-licenses $C/licenses/

# 5. The package file
chmod -R u=rwX,go=rX /pkg
chmod 755 /pkg/lonelystar /pkg/ui/api.cgi $C/chromium
mkdir -p /spk/scripts
tar -C /pkg --format=gnu --owner=root --group=root -czf /spk/package.tgz $(ls /pkg)
sed "s/@VERSION@/$VERSION/; s/@SIZE@/$(du -sk /pkg | cut -f1)/; s/@MD5@/$(md5sum </spk/package.tgz | cut -d' ' -f1)/" spk/INFO >/spk/INFO
cp -r spk/conf /spk/
for s in preinst postinst preuninst preupgrade postupgrade; do printf '#!/bin/sh\nexit 0\n' >/spk/scripts/$s; done
cp spk/scripts/* /spk/scripts/
chmod 755 /spk/scripts/*
rsvg-convert -w 64 -h 64 spk/icon.svg -o /spk/PACKAGE_ICON.PNG
rsvg-convert -w 256 -h 256 spk/icon.svg -o /spk/PACKAGE_ICON_256.PNG
tar -C /spk --format=ustar --owner=root --group=root -cf /LonelyStar.spk INFO package.tgz scripts conf PACKAGE_ICON.PNG PACKAGE_ICON_256.PNG
