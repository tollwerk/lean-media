# Image of lean-media: the static Go program and only the tools it calls.
# Every tool is pinned: base images by digest, tags with a checked commit,
# tarballs with SHA-256, Go and npm dependencies with their checksum files in
# docker/, Alpine packages of tools by version. Their libraries and the
# security updates of the base follow the Alpine 3.25 branch. Only the build
# stages download; nothing in the final image needs the network. The license
# texts of every part go to /usr/share/licenses.

ARG ALPINE=alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
ARG GOLANG=golang:1.27-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa
# Versions of the parts built from source; the stage sbom names them for Syft
ARG JPEGLI_COMMIT=c7d342c25d3587ac0110c915989ad94f414b6c8d
ARG LIBJXL_VERSION=0.13.0
ARG LIBAVIF_VERSION=1.4.2
ARG VIPS_VERSION=8.19.0
ARG FFMPEG_VERSION=9.1

# lean-media itself: static, no cgo, no third-party modules
FROM ${GOLANG} AS go
ARG VERSION=dev
WORKDIR /src
RUN --mount=type=bind,target=/src \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w -X main.version=${VERSION}" \
        -o /out/lean-media ./cmd/lean-media \
 && install -D -m 0644 /src/LICENSE.md /out/licenses/lean-media/LICENSE.md \
 && install -D -m 0644 "$(go env GOROOT)/LICENSE" /out/licenses/go/LICENSE

# primitive for the previews, pinned by docker/primitive/go.mod and go.sum
FROM ${GOLANG} AS primitive
WORKDIR /src
COPY docker/primitive/go.mod docker/primitive/go.sum ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' \
        -o /out/primitive github.com/fogleman/primitive \
 && for dir in $(go list -deps -f '{{with .Module}}{{.Path}}={{.Dir}}{{end}}' github.com/fogleman/primitive | sort -u); do \
        name="${dir%%=*}"; mkdir -p "/out/licenses/primitive/${name}"; \
        cp "${dir#*=}"/LICENSE* "/out/licenses/primitive/${name}/"; \
        if [ -d "${dir#*=}/licenses" ]; then cp -r "${dir#*=}/licenses" "/out/licenses/primitive/${name}/"; fi; \
    done

# jpegli: cjpegli alone. It has no releases, so a commit pins it, and it does
# not tell its version: lean-media reads that from the file beside it.
# highway, libpng and libjpeg-turbo come from Alpine; the libjpeg-turbo
# submodule supplies only the headers of jpegli.
FROM ${ALPINE} AS jpegli
ARG JPEGLI_COMMIT
RUN apk add --no-cache build-base cmake git linux-headers \
        highway-dev libjpeg-turbo-dev libpng-dev zlib-dev
RUN git init -q /jpegli \
 && git -C /jpegli fetch -q --depth 1 https://github.com/google/jpegli "${JPEGLI_COMMIT}" \
 && git -C /jpegli checkout -q "${JPEGLI_COMMIT}" \
 && git -C /jpegli submodule update --init --depth 1 third_party/libjpeg-turbo third_party/skcms \
 && cmake -S /jpegli -B /jpegli/build \
        -DCMAKE_BUILD_TYPE=Release \
        -DCMAKE_POLICY_VERSION_MINIMUM=3.5 \
        -DBUILD_SHARED_LIBS=OFF \
        -DBUILD_TESTING=OFF \
        -DJPEGLI_BUNDLE_LIBPNG=OFF \
        -DJPEGLI_FORCE_SYSTEM_HWY=ON \
        -DJPEGLI_ENABLE_SKCMS=ON \
        -DJPEGLI_ENABLE_JPEGLI_LIBJPEG=OFF \
        -DJPEGLI_ENABLE_BENCHMARK=OFF \
        -DJPEGLI_ENABLE_DOXYGEN=OFF \
        -DJPEGLI_ENABLE_FUZZERS=OFF \
        -DJPEGLI_ENABLE_JNI=OFF \
        -DJPEGLI_ENABLE_MANPAGES=OFF \
        -DJPEGLI_ENABLE_OPENEXR=OFF \
        -DJPEGLI_ENABLE_SJPEG=OFF \
        -DJPEGLI_ENABLE_TCMALLOC=OFF \
 && cmake --build /jpegli/build -j"$(nproc)" --target cjpegli \
 && install -D -s -m 0755 /jpegli/build/tools/cjpegli /out/bin/cjpegli \
 && mkdir -p /out/share/lean-media \
 && version="$(sed -n 's/^set(JPEGLI_M[AI][JN]OR_VERSION \([0-9]*\))/\1/p; s/^set(JPEGLI_PATCH_VERSION \([0-9]*\))/\1/p' /jpegli/lib/CMakeLists.txt | paste -sd .)" \
 && echo "${version}-$(echo "${JPEGLI_COMMIT}" | cut -c 1-8)" > /out/share/lean-media/cjpegli.version \
 && grep -qE '^[0-9]+\.[0-9]+\.[0-9]+-[0-9a-f]{8}$' /out/share/lean-media/cjpegli.version \
 && install -D -m 0644 /jpegli/LICENSE /out/licenses/jpegli/LICENSE \
 && install -m 0644 /jpegli/PATENTS /out/licenses/jpegli/PATENTS \
 && install -D -m 0644 /jpegli/third_party/skcms/LICENSE /out/licenses/jpegli/skcms/LICENSE

# libjxl: cjxl, djxl and ssimulacra2 with the shared libjxl they need. brotli
# and highway come from Alpine, as do libpng and libjpeg-turbo.
FROM ${ALPINE} AS jxl
ARG LIBJXL_VERSION
ARG LIBJXL_COMMIT=5a7da83447212fe4900fc29ce97430b881caa67e
RUN apk add --no-cache build-base cmake git linux-headers \
        brotli-dev highway-dev libjpeg-turbo-dev libpng-dev zlib-dev
RUN git clone --depth 1 --branch "v${LIBJXL_VERSION}" https://github.com/libjxl/libjxl /libjxl \
 && test "$(git -C /libjxl rev-parse HEAD)" = "${LIBJXL_COMMIT}" \
 && git -C /libjxl submodule update --init --depth 1 third_party/skcms \
 && cmake -S /libjxl -B /libjxl/build \
        -DCMAKE_BUILD_TYPE=Release \
        -DCMAKE_POLICY_VERSION_MINIMUM=3.5 \
        -DBUILD_SHARED_LIBS=ON \
        -DBUILD_TESTING=OFF \
        -DJPEGXL_FORCE_SYSTEM_BROTLI=ON \
        -DJPEGXL_FORCE_SYSTEM_HWY=ON \
        -DJPEGXL_ENABLE_DEVTOOLS=ON \
        -DJPEGXL_ENABLE_BENCHMARK=OFF \
        -DJPEGXL_ENABLE_DOXYGEN=OFF \
        -DJPEGXL_ENABLE_EXAMPLES=OFF \
        -DJPEGXL_ENABLE_FUZZERS=OFF \
        -DJPEGXL_ENABLE_JNI=OFF \
        -DJPEGXL_ENABLE_MANPAGES=OFF \
        -DJPEGXL_ENABLE_OPENEXR=OFF \
        -DJPEGXL_ENABLE_PLUGINS=OFF \
        -DJPEGXL_ENABLE_SJPEG=OFF \
        -DJPEGXL_ENABLE_TCMALLOC=OFF \
        -DJPEGXL_ENABLE_VIEWERS=OFF \
 && cmake --build /libjxl/build -j"$(nproc)" --target cjxl djxl ssimulacra2 \
 && mkdir -p /out/bin /out/lib \
 && find /libjxl/build -type f \( -name cjxl -o -name djxl -o -name ssimulacra2 \) \
        -exec install -s -m 0755 {} /out/bin/ \; \
 && cp -P /libjxl/build/lib/libjxl.so.0.13* /libjxl/build/lib/libjxl_cms.so.0.13* \
        /libjxl/build/lib/libjxl_threads.so.0.13* /out/lib/ \
 && strip /out/lib/*.so.*.*.* \
 && install -D -m 0644 /libjxl/LICENSE /out/licenses/libjxl/LICENSE \
 && install -m 0644 /libjxl/PATENTS /out/licenses/libjxl/PATENTS \
 && install -D -m 0644 /libjxl/third_party/skcms/LICENSE /out/licenses/libjxl/skcms/LICENSE

# avifenc without libyuv, whose conversion to YUV 4:4:4 lost accuracy between
# the versions 0.0.1928 and 0.0.1985 of Alpine 3.24 and 3.25: a photo needed up
# to 13 % more bytes for the same score, and some never reached a high one. The
# conversion of libavif itself is exact. avifdec stays that of Alpine.
FROM ${ALPINE} AS avif
ARG LIBAVIF_VERSION
ARG LIBAVIF_COMMIT=c5240fc79fe5c2407e10afd35f5505ef6333ea49
RUN apk add --no-cache build-base cmake git aom-dev libjpeg-turbo-dev libpng-dev zlib-dev
RUN git clone --depth 1 --branch "v${LIBAVIF_VERSION}" https://github.com/AOMediaCodec/libavif /libavif \
 && test "$(git -C /libavif rev-parse HEAD)" = "${LIBAVIF_COMMIT}" \
 && cmake -S /libavif -B /libavif/build \
        -DCMAKE_BUILD_TYPE=Release \
        -DBUILD_SHARED_LIBS=OFF \
        -DAVIF_BUILD_APPS=ON \
        -DAVIF_BUILD_TESTS=OFF \
        -DAVIF_CODEC_AOM=SYSTEM \
        -DAVIF_CODEC_AOM_DECODE=OFF \
        -DAVIF_JPEG=SYSTEM \
        -DAVIF_ZLIBPNG=SYSTEM \
        -DAVIF_LIBYUV=OFF \
        -DAVIF_LIBSHARPYUV=OFF \
        -DAVIF_LIBXML2=OFF \
 && cmake --build /libavif/build -j"$(nproc)" --target avifenc \
 && /libavif/build/avifenc --version | grep -q 'libyuv : unavailable' \
 && install -D -s -m 0755 /libavif/build/avifenc /out/bin/avifenc

# libvips with JPEG, PNG, WebP, EXIF, lcms and the built-in GIF loader only,
# accelerated with highway, which libjxl needs in the image anyway
FROM ${ALPINE} AS vips
SHELL ["/bin/ash", "-eo", "pipefail", "-c"]
ARG VIPS_VERSION
ARG VIPS_SHA256=a2eb91459bd12bbe25c5a76e186efb410f56291bec4b8939a40f80228c153464
RUN apk add --no-cache build-base meson pkgconf glib-dev expat-dev \
        libjpeg-turbo-dev libpng-dev libwebp-dev libexif-dev lcms2-dev highway-dev
WORKDIR /vips
RUN wget -q -O /vips.tar.xz "https://github.com/libvips/libvips/releases/download/v${VIPS_VERSION}/vips-${VIPS_VERSION}.tar.xz" \
 && echo "${VIPS_SHA256}  /vips.tar.xz" | sha256sum -c - \
 && tar -xJf /vips.tar.xz --strip-components=1 \
 && meson setup build --prefix=/usr/local --libdir=lib --buildtype=release \
        -Dauto_features=disabled \
        -Djpeg=enabled -Dpng=enabled -Dwebp=enabled -Dexif=enabled -Dlcms=enabled -Dhighway=enabled \
        -Dnsgif=true -Dppm=false -Dqoi=false -Danalyze=false -Dradiance=false \
        -Dmodules=disabled -Dintrospection=disabled -Dvapi=false \
        -Dcplusplus=false -Ddeprecated=false -Dexamples=false \
        -Ddocs=false -Dcpp-docs=false -Dman=false -Dpo=false -Dtests=false \
 && meson compile -C build \
 && DESTDIR=/stage meson install -C build --strip \
 && mkdir -p /out/bin /out/lib \
 && cp /stage/usr/local/bin/vips /stage/usr/local/bin/vipsheader /out/bin/ \
 && cp -P /stage/usr/local/lib/libvips.so.* /out/lib/ \
 && install -D -m 0644 LICENSE /out/licenses/libvips/LICENSE \
 && install -D -m 0644 libvips/foreign/libnsgif/COPYING /out/licenses/libvips/libnsgif/COPYING

# FFmpeg: LGPL, with only the parts lean-media uses: ffprobe with the demuxers
# and parsers of the containers lean-media recognizes, MP4, Matroska and WebM,
# Ogg, MP3 and WAV; ffmpeg with the GIF decoder, the scaler and the encoders
# libaom and libvpx from Alpine, for the video of an animated GIF
FROM ${ALPINE} AS ffmpeg
SHELL ["/bin/ash", "-eo", "pipefail", "-c"]
ARG FFMPEG_VERSION
ARG FFMPEG_SHA256=1a4d394ae63d190a526cd052eb4415c156b5c5e2df37efab41a7de0b8fde2433
RUN apk add --no-cache build-base pkgconf aom-dev libvpx-dev
WORKDIR /ffmpeg
RUN wget -q -O /ffmpeg.tar.xz "https://ffmpeg.org/releases/ffmpeg-${FFMPEG_VERSION}.tar.xz" \
 && echo "${FFMPEG_SHA256}  /ffmpeg.tar.xz" | sha256sum -c - \
 && tar -xJf /ffmpeg.tar.xz --strip-components=1 \
 && ./configure \
        --disable-everything --disable-autodetect --disable-network \
        --disable-programs --enable-ffmpeg --enable-ffprobe \
        --disable-avdevice --disable-doc --disable-debug --disable-x86asm --enable-small \
        --enable-protocol=file \
        --enable-demuxer=gif,mov,matroska,ogg,mp3,wav \
        --enable-parser=aac,ac3,av1,flac,gif,h264,hevc,mpeg4video,mpegaudio,opus,vorbis,vp3,vp8,vp9 \
        --enable-decoder=gif --enable-filter=scale,format \
        --enable-libaom --enable-encoder=libaom_av1 \
        --enable-libvpx --enable-encoder=libvpx_vp9 \
        --enable-muxer=mp4,webm \
 && make -j"$(nproc)" ffmpeg ffprobe \
 && mkdir -p /out/bin \
 && install -s -m 0755 ffmpeg ffprobe /out/bin/ \
 && install -D -m 0644 COPYING.LGPLv2.1 /out/licenses/ffmpeg/COPYING.LGPLv2.1 \
 && install -m 0644 LICENSE.md /out/licenses/ffmpeg/LICENSE.md

# SVGO with exactly the packages in docker/svgo/package-lock.json
FROM ${ALPINE} AS svgo
RUN apk add --no-cache npm
WORKDIR /svgo
COPY docker/svgo/package.json docker/svgo/package-lock.json ./
RUN npm ci --omit=dev --ignore-scripts --no-audit --no-fund \
 && find node_modules \( -name '*.md' -o -name '*.d.ts' -o -name '*.map' \) \
        ! -iname 'licen[cs]e*' ! -iname 'copying*' ! -iname 'notice*' -type f -delete \
 && rm -rf node_modules/svgo/dist node_modules/svgo/types node_modules/.package-lock.json

# License texts of the Alpine packages and the Rust crates of oxipng and
# pngquant, every file pinned by SHA-256 in docker/licenses/
FROM ${ALPINE} AS licenses
COPY docker/licenses/ /licenses/
RUN sh /licenses/fetch.sh /licenses/alpine.txt /out/licenses \
 && sh /licenses/fetch.sh /licenses/common.txt /out/licenses \
 && sh /licenses/crates.sh /licenses/crates.txt /out/licenses

# Syft finds no program built from source; this CycloneDX file names them
# with version, CPE and purl, and Syft reads it from the image
FROM ${ALPINE} AS sbom
ARG JPEGLI_COMMIT
ARG LIBJXL_VERSION
ARG LIBAVIF_VERSION
ARG VIPS_VERSION
ARG FFMPEG_VERSION
RUN mkdir -p /out && cat > /out/built-from-source.cdx.json <<EOF
{
  "bomFormat": "CycloneDX",
  "specVersion": "1.5",
  "version": 1,
  "components": [
    {"type": "application", "name": "jpegli", "version": "${JPEGLI_COMMIT}",
     "purl": "pkg:github/google/jpegli@${JPEGLI_COMMIT}",
     "licenses": [{"license": {"id": "BSD-3-Clause"}}]},
    {"type": "library", "name": "libjxl", "version": "${LIBJXL_VERSION}",
     "cpe": "cpe:2.3:a:libjxl_project:libjxl:${LIBJXL_VERSION}:*:*:*:*:*:*:*",
     "purl": "pkg:github/libjxl/libjxl@v${LIBJXL_VERSION}",
     "licenses": [{"license": {"id": "BSD-3-Clause"}}]},
    {"type": "library", "name": "libavif", "version": "${LIBAVIF_VERSION}",
     "cpe": "cpe:2.3:a:aomedia:libavif:${LIBAVIF_VERSION}:*:*:*:*:*:*:*",
     "purl": "pkg:github/AOMediaCodec/libavif@v${LIBAVIF_VERSION}",
     "licenses": [{"license": {"id": "BSD-2-Clause"}}]},
    {"type": "library", "name": "libvips", "version": "${VIPS_VERSION}",
     "cpe": "cpe:2.3:a:libvips:libvips:${VIPS_VERSION}:*:*:*:*:*:*:*",
     "purl": "pkg:github/libvips/libvips@v${VIPS_VERSION}",
     "licenses": [{"license": {"id": "LGPL-2.1-or-later"}}]},
    {"type": "application", "name": "ffmpeg", "version": "${FFMPEG_VERSION}",
     "cpe": "cpe:2.3:a:ffmpeg:ffmpeg:${FFMPEG_VERSION}:*:*:*:*:*:*:*",
     "purl": "pkg:generic/ffmpeg@${FFMPEG_VERSION}?download_url=https://ffmpeg.org/releases/ffmpeg-${FFMPEG_VERSION}.tar.xz",
     "licenses": [{"license": {"id": "LGPL-2.1-or-later"}}]}
  ]
}
EOF

# Runtime: the remaining tools from Alpine and an unprivileged user
FROM ${ALPINE}
RUN apk upgrade --no-cache \
 && apk add --no-cache \
        aom-libs brotli-libs expat glib lcms2 libexif libhwy libjpeg-turbo libpng libstdc++ libvpx libwebp \
        libavif-apps~1.4.2 libwebp-tools~1.6.0 oxipng~9.1.5 pngquant~3.0.3 nodejs~26.15.1 icu-data-en \
 && rm /usr/bin/avifenc \
 && addgroup -S -g 10001 lean-media \
 && adduser -S -D -H -u 10001 -G lean-media -h /var/lib/lean-media lean-media \
 && install -d -o lean-media -g lean-media -m 0755 /var/lib/lean-media \
 && install -d -o lean-media -g lean-media -m 0750 /data \
 && ln -s ../lib/svgo/node_modules/svgo/bin/svgo.js /usr/local/bin/svgo
COPY --from=vips /out/lib/ /usr/local/lib/
COPY --from=vips /out/bin/ /usr/local/bin/
COPY --from=jpegli /out/bin/ /usr/local/bin/
COPY --from=jpegli /out/share/ /usr/local/share/
COPY --from=jxl /out/lib/ /usr/local/lib/
COPY --from=jxl /out/bin/ /usr/local/bin/
COPY --from=avif /out/bin/ /usr/local/bin/
COPY --from=ffmpeg /out/bin/ /usr/local/bin/
COPY --from=primitive /out/primitive /usr/local/bin/
COPY --from=svgo /svgo/node_modules/ /usr/local/lib/svgo/node_modules/
COPY --from=go /out/lean-media /usr/local/bin/
COPY --from=go /out/licenses/ /usr/share/licenses/
COPY --from=primitive /out/licenses/ /usr/share/licenses/
COPY --from=jpegli /out/licenses/ /usr/share/licenses/
COPY --from=jxl /out/licenses/ /usr/share/licenses/
COPY --from=vips /out/licenses/ /usr/share/licenses/
COPY --from=ffmpeg /out/licenses/ /usr/share/licenses/
COPY --from=licenses /out/licenses/ /usr/share/licenses/
COPY docker/SOURCES.md /usr/share/licenses/
COPY --from=sbom /out/built-from-source.cdx.json /usr/local/share/sbom/
USER 10001:10001
WORKDIR /var/lib/lean-media
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/lean-media"]
