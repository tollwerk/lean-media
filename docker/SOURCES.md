# Sources of the parts of this image

lean-media is licensed under the MIT License. The image contains third-party programs under their own licenses. The license texts of every part lie next to this file: of the parts built for this image, of the Alpine packages by their origin package, of the Rust crates of oxipng and pngquant in `rust/`, and the full texts of GPL-2.0, GPL-3.0, LGPL-2.0, LGPL-2.1, Apache-2.0, MPL-2.0, CC0-1.0 and MIT in `common/`. `docker/licenses/` in the repository pins every file by SHA-256.

| Part | License | Source |
| --- | --- | --- |
| lean-media | MIT | <https://github.com/tollwerk/lean-media>, the tag of the image version |
| jpegli c7d342c2: cjpegli | BSD-3-Clause | <https://github.com/google/jpegli/tree/c7d342c25d3587ac0110c915989ad94f414b6c8d> |
| libjxl 0.13.0: cjxl, djxl, ssimulacra2 | BSD-3-Clause | <https://github.com/libjxl/libjxl/tree/v0.13.0> |
| libavif 1.4.2: avifenc | BSD-2-Clause | <https://github.com/AOMediaCodec/libavif/tree/v1.4.2> |
| libvips 8.19.0 | LGPL-2.1-or-later | <https://github.com/libvips/libvips/releases/tag/v8.19.0>, the release archive with the SHA-256 and build configuration in the Dockerfile of lean-media |
| FFmpeg 9.1, minimal ffmpeg and ffprobe | LGPL-2.1-or-later | <https://ffmpeg.org/releases/ffmpeg-9.1.tar.xz>, with the SHA-256 and build configuration in the Dockerfile of lean-media |
| primitive and its Go modules | MIT and others, see `primitive/` | <https://github.com/fogleman/primitive>, versions in `docker/primitive/go.sum` of lean-media |
| SVGO and its npm packages | MIT and others, in each package | <https://github.com/svg/svgo>, versions in `docker/svgo/package-lock.json` of lean-media |
| pngquant 3.0.3 | GPL-3.0-or-later | the Alpine 3.25 package; <https://github.com/kornelski/pngquant/tree/3.0.3> and the Alpine `aports` repository |
| oxipng, libavif, libaom, libvpx, libwebp, Node.js and the Alpine base | their own licenses | the Alpine 3.25 packages; the Alpine `aports` repository |

## Written offer of the source

On request, the maintainer of lean-media, Joschi Kuphal, provides the complete corresponding source code of every part of this image under the GPL or the LGPL, pngquant with the Rust crates it was built with included, for at least three years after the last distribution of the image version, at no charge beyond the cost of providing it. Requests go to the issue tracker at <https://github.com/tollwerk/lean-media/issues> and name the image version.
