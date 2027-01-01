# Changelog

All notable changes to this project are documented in this file. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses [Semantic Versioning](https://semver.org/).

## Unreleased

### Added

- Specification of the command line, the HTTP service and the info document, with the schema of the info document.
- Analysis of JPEG, PNG, GIF, WebP, AVIF, JPEG XL, SVG, MP4, Matroska, Ogg, MP3 and WAV: kind, size, colors, transparency, metadata, color profile, streams and the position of the MP4 index.
- Optimization of photos and graphics: renditions per crop and width with a jpegli or PNG fallback and smaller variants in JPEG XL, AVIF, WebP and PNG8 at the same SSIMULACRA 2 score, and a blurred SVG preview.
- SVGO for vector graphics and a faststart copy of MP4 files, done by lean-media itself.
- Commands `info`, `optimize`, `faststart`, `serve`, `tools` and `version`, and an HTTP service with a stored job queue.
- Container image with every tool, built from pinned sources, with the license texts and sources of its parts in `/usr/share/licenses`.
- Integration tests that run the real tools in the image.
- Pipeline that builds the image, runs the integration tests in it and sends its SBOM to Dependency-Track.
- `DELETE /media/{sha256}/results/{recipe}` for the caller to delete a fetched result; data nobody deletes goes after 24 hours.
- Animations in PNG, WebP, AVIF and JPEG XL stay unchanged, like animated GIF.
- A CycloneDX file in the image names jpegli, libjxl, libavif, libvips and FFmpeg for the SBOM; the image holds the license text of every part.
- `video` in the recipe turns an animated GIF into a silent video in AV1 and VP9 (#1).
- Renovate keeps the base images, jpegli, libjxl, libavif, libvips, FFmpeg, SVGO, primitive and the images of the pipeline up to date; an update merges itself once the image is built and tested.

### Changed

- The quality target of a recipe applies to photos; graphics keep their target of 90, as their text and lines show every loss.
- A crop wider than every requested width gets no rendition in its full width; it stays the fallback for widths above the crop and for a recipe without widths.

### Fixed

- A second request for the same file, content and recipe gets the unfinished job instead of a new one at the end of the queue. A caller that had lost its jobs waited for the old ones to end before its own began.
- Findings of code review 9: deep nesting and too many boxes in MP4 files, relative paths, jobs that end the service again after every restart, answers that revealed files outside the roots, files changed or swapped back during the work, many GPS pointers in EXIF, photos with an edge under 8 pixels, SVG in ISO-8859-1, HEIC taken for video, MP4 with trailing bytes and QuickTime without `ftyp`, JPEG XL boxes of size 0 and 64 bits, fill bytes before JPEG markers, directories and named pipes as job paths, equal recipes with different hashes, faststart files with unusual extensions, negative limits, jobs queued twice at the start, a store without cleanup, the bit depth of AVIF and JPEG XL, and tag images replaced by branch pipelines.
