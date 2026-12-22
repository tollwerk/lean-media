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
