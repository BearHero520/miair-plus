#!/bin/bash
# Runs only in a disposable Debian 12 build container, never on the NAS.
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
SHAIRPORT_SYNC_COMMIT="ae361563cc0b67bd123899e6a12f13eaa5ce00b0"
NQPTP_TAG="1.2.9"
SKIP_SOURCES="${MIAIR_SKIP_SOURCES:-0}"
apt-get update
apt-get install -y --no-install-recommends build-essential git ca-certificates autoconf automake libtool pkg-config nasm curl xz-utils libpopt-dev libconfig-dev libavahi-client-dev libssl-dev libsoxr-dev libplist-dev libsodium-dev uuid-dev libgcrypt20-dev xxd libplist-utils libmp3lame-dev libasound2-dev libasound2-data libcap2-bin
mkdir -p /build /out/bin /out/lib /out/share/alsa /out/licenses
if [[ "$SKIP_SOURCES" != "1" ]]; then
  mkdir -p /out/sources
fi
cd /build
git clone --depth 1 --branch n8.1 https://github.com/FFmpeg/FFmpeg.git ffmpeg
cd ffmpeg
./configure --prefix=/opt/miair-audio --disable-everything --disable-autodetect --disable-doc --disable-debug --disable-ffplay --enable-small --enable-shared --disable-static --enable-gpl --enable-version3 --enable-openssl --enable-libmp3lame --enable-alsa --enable-ffmpeg --enable-ffprobe --enable-avcodec --enable-avformat --enable-avutil --enable-swresample --enable-avfilter --enable-protocol=file,pipe,http,https,tcp,tls,crypto,udp --enable-demuxer=pcm_s16be,pcm_s16le,mov,mp3,aac,flac,wav,ogg --enable-muxer=mp3,mp4,ipod,adts,wav,pcm_s16le --enable-parser=aac,mpegaudio,flac,opus,vorbis --enable-decoder=alac,aac,mp3,flac,pcm_s16le,pcm_s16be,pcm_s24le,pcm_s32le,vorbis,opus --enable-encoder=libmp3lame,pcm_s16le,alac --enable-filter=aresample,aformat,anull,volume,asetpts,atrim,sine --enable-indev=lavfi --enable-outdev=alsa --enable-bsf=aac_adtstoasc
make -j"$(nproc)"
make install
git rev-parse HEAD > /out/licenses/ffmpeg.commit
if [[ "$SKIP_SOURCES" != "1" ]]; then
  git archive --format=tar HEAD | xz -T0 > /out/sources/ffmpeg-source.tar.xz
fi
cp COPYING.GPLv3 /out/licenses/FFmpeg-COPYING
export PKG_CONFIG_PATH=/opt/miair-audio/lib/pkgconfig
export LD_LIBRARY_PATH=/opt/miair-audio/lib
cd /build
# Pinned development commit (5.8.3-dev-14+) includes:
# - Apple Home speaker panel artwork & controls (5.8.3-dev-5-g55cd3832, --with-mrp-relay)
# - Native custom AirPlay 2 RTSP port support
git clone --branch development --single-branch https://github.com/mikebrady/shairport-sync.git
cd shairport-sync
git checkout --detach "$SHAIRPORT_SYNC_COMMIT"
autoreconf -fi
./configure --prefix=/opt/miair-airplay2 --sysconfdir=/etc --with-stdout --with-avahi --with-ssl=openssl --with-airplay-2 --with-mrp-relay --with-soxr --with-metadata --with-metadata-multicast
make -j"$(nproc)"
cp shairport-sync /out/bin/shairport-sync.real
git rev-parse HEAD > /out/licenses/shairport-sync.commit
if [[ "$SKIP_SOURCES" != "1" ]]; then
  git archive --format=tar HEAD | xz -T0 > /out/sources/shairport-sync-source.tar.xz
fi
cp COPYING /out/licenses/Shairport-Sync-COPYING
cd /build
# NQPTP 1.2.9 provides smi11 required by Shairport Sync 5.8.3-dev.
git clone --depth 1 --branch "$NQPTP_TAG" https://github.com/mikebrady/nqptp.git
cd nqptp
autoreconf -fi
./configure --prefix=/opt/miair-airplay2
make -j"$(nproc)"
cp nqptp /out/bin/nqptp
git rev-parse HEAD > /out/licenses/nqptp.commit
if [[ "$SKIP_SOURCES" != "1" ]]; then
  git archive --format=tar HEAD | xz -T0 > /out/sources/nqptp-source.tar.xz
fi
cp COPYING /out/licenses/NQPTP-COPYING
cp /opt/miair-audio/bin/ffmpeg /out/bin/ffmpeg.real
cp /opt/miair-audio/bin/ffprobe /out/bin/ffprobe.real
cp -L /opt/miair-audio/lib/*.so.* /out/lib/
cp -RL /usr/share/alsa/. /out/share/alsa/
dpkg-query -W -f='${source:Package}=${source:Version}\n' libasound2-data >> /out/licenses/debian-source-versions.txt
# ldd includes the transitive dependencies. Keep fnOS's libc/loader; all bundled
# binaries are built against Debian 12 glibc for fnOS compatibility.
ldd /out/bin/*.real /out/bin/nqptp | awk '/=> \// {print $3}' | sort -u > /build/libraries
while IFS= read -r lib; do
  case "$(basename "$lib")" in libc.so.*|libm.so.*|libpthread.so.*|librt.so.*|libdl.so.*) continue ;; esac
  cp -L "$lib" /out/lib/
  if [[ "$lib" != /opt/miair-audio/* ]]; then
    package=$( { dpkg-query -S "$lib" 2>/dev/null || dpkg-query -S "$(readlink -f "$lib")" 2>/dev/null || dpkg-query -S "${lib#/usr}" 2>/dev/null; } | sed -n '1s/: \/.*//p')
    if [[ -n "$package" ]]; then dpkg-query -W -f='${source:Package}=${source:Version}\n' "$package" >> /out/licenses/debian-source-versions.txt; fi
  fi
done < /build/libraries
sort -u -o /out/licenses/debian-source-versions.txt /out/licenses/debian-source-versions.txt
if [[ "$SKIP_SOURCES" != "1" ]]; then
  cat > /etc/apt/sources.list.d/miair-sources.list <<'EOF'
deb-src [signed-by=/usr/share/keyrings/debian-archive-keyring.gpg] http://deb.debian.org/debian bookworm main
deb-src [signed-by=/usr/share/keyrings/debian-archive-keyring.gpg] http://deb.debian.org/debian bookworm-updates main
deb-src [signed-by=/usr/share/keyrings/debian-archive-keyring.gpg] http://security.debian.org/debian-security bookworm-security main
EOF
  apt-get update
  cd /out/sources
  while IFS= read -r source; do apt-get source --download-only "$source"; done < /out/licenses/debian-source-versions.txt
fi
for program in ffmpeg ffprobe shairport-sync; do
  cat > "/out/bin/$program" <<'EOF'
#!/bin/sh
set -eu
base=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
export LD_LIBRARY_PATH="$base/lib${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
if [ -z "${ALSA_CONFIG_PATH:-}" ] && [ -f "$base/share/alsa/alsa.conf" ]; then
  export ALSA_CONFIG_PATH="$base/share/alsa/alsa.conf"
fi
if [ -z "${ALSA_CONFIG_DIR:-}" ] && [ -d "$base/share/alsa" ]; then
  export ALSA_CONFIG_DIR="$base/share/alsa"
fi
exec "$base/bin/$(basename "$0").real" "$@"
EOF
done
chmod 755 /out/bin/*
strip --strip-unneeded /out/bin/*.real /out/bin/nqptp /out/lib/*.so.*
/out/bin/ffmpeg -version
/out/bin/ffmpeg -hide_banner -devices | grep -qE '[[:space:]]D?E[[:space:]]+alsa([[:space:]]|$)'
/out/bin/ffmpeg -hide_banner -h muxer=alsa >/dev/null
test -f /out/share/alsa/alsa.conf
sps_version=$(/out/bin/shairport-sync -V)
echo "$sps_version"
echo "$sps_version" | grep -q -- '-AirPlay2-smi11-'
echo "$sps_version" | grep -q -- '-mrp-'
nqptp_version=$(/out/bin/nqptp -V)
echo "$nqptp_version"
echo "$nqptp_version" | grep -q -- 'smi11'
cp /workspace/scripts/build-airplay2.sh /out/licenses/build-airplay2.sh
cd /out
find bin lib share licenses -type f -print0 | sort -z | xargs -0 sha256sum > SHA256SUMS
