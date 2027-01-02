# Changelog

All notable changes to this project are documented in this file. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses [Semantic Versioning](https://semver.org/).

## Unreleased

## 1.1.0 - 2027-01-02

### Added

- `serve --token` shares one service among projects: each has a token, uploads its files with `PUT /media/{sha256}/original` and sees only its own data. Their jobs take turns, and an original goes once its jobs have ended, at the latest after 24 hours. With `--root`, requests and answers stay as in version 1.0.
- `--max-original-bytes` bounds the originals and the results of each project, 10 GB each by default.
- `--max-image-bytes` bounds images and SVG, which lean-media reads into memory. The default stays 256 MB.

### Changed

- The service returns the memory of the analysis of a large image before the tools start. This lowers the peak of a job with a large picture.
- The analysis of an SVG needs less memory, as it makes no copies of the document.

### Fixed

- Deleting a result and the expiry read the stored jobs one at a time, so many jobs no longer exhaust the memory.
- Files that an interrupted write left in the store expire after 24 hours.

## 1.0.0 - 2027-01-01

First release.

### Added

- Specification of the command line, the HTTP service and the info document, with the schema of the info document.
- Analysis of JPEG, PNG, GIF, WebP, AVIF, JPEG XL, SVG, MP4, Matroska, Ogg, MP3 and WAV: kind, size, colors, transparency, metadata, color profile, streams and the position of the MP4 index.
- Optimization of photos and graphics: renditions per crop and width with a jpegli or PNG fallback and smaller variants in JPEG XL, AVIF, WebP and PNG8 at the same SSIMULACRA 2 score, and a blurred SVG preview.
- A search per picture and width for the lowest setting that reaches the quality target; for AVIF its last steps run at the thorough speed 3 of avifenc.
- The quality target of a recipe for photos; graphics keep a target of 90, as their text and lines show every loss.
- A crop wider than every requested width stays the fallback for widths above it and gets no rendition in its full width.
- SVGO for vector graphics and a faststart copy of MP4 files, done by lean-media itself.
- Commands `info`, `optimize`, `faststart`, `serve`, `tools` and `version`, and an HTTP service with a stored job queue, in which a second request for the same file and recipe gets the unfinished job.
- Container image with every tool, built from pinned sources, with the license texts and sources of its parts in `/usr/share/licenses`.
- Integration tests that run the real tools in the image.
- Pipeline that builds the image, runs the integration tests in it and sends its SBOM to Dependency-Track.
- `DELETE /media/{sha256}/results/{recipe}` for the caller to delete a fetched result; data nobody deletes goes after 24 hours.
- Animations in PNG, WebP, AVIF and JPEG XL stay unchanged, like animated GIF.
- A CycloneDX file in the image names jpegli, libjxl, libavif, libvips and FFmpeg for the SBOM; the image holds the license text of every part.
- `video` in the recipe turns an animated GIF into a silent video in AV1 and VP9 (#1).
- Renovate keeps the base images, jpegli, libjxl, libavif, libvips, FFmpeg, SVGO, primitive and the images of the pipeline up to date; an update merges itself once the image is built and tested.
