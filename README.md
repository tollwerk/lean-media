# lean-media

lean-media analyzes images, vector graphics, video and audio and produces the smallest files that keep a defined perceived quality. It is one program with a command line and an HTTP service, without ties to a CMS or framework.

- **Images:** every rendition, a crop at a width, gets an optimized fallback (JPEG with jpegli, PNG with oxipng or as palette with pngquant) and the variants in JPEG XL, AVIF and WebP that are smaller than the fallback at the same SSIMULACRA 2 score, ordered by size. A small SVG of blurred shapes stands in for the image while it loads.
- **Vector graphics:** SVGO with several passes; the input stays if SVGO fails or does not shrink it.
- **Animated GIF:** on request a silent video in AV1 and VP9, without metadata, if it is smaller than the GIF.
- **Video and audio:** analysis of container and streams, and a copy of an MP4 with its index moved to the front.
- **Info:** everything lean-media learns about a medium, every variant with tool, setting, size and score, and the reason for every rejected candidate, as one JSON document.

The [specification](docs/spec.md) is binding; the info document follows the [schema](docs/info.schema.json).

## Usage

The image holds every tool lean-media calls:

```sh
docker build --tag lean-media .
docker run --rm --volume "$PWD:/media:ro" lean-media info /media/photo.jpg
docker run --rm --user "$(id -u):$(id -g)" --volume "$PWD:/media" lean-media optimize /media/photo.jpg --width 640 --width 1280 --out /media/out
docker run --rm --volume "$PWD/media:/media:ro" --volume lean-media:/data --publish 8080:8080 \
  lean-media serve --root /media --store /data
```

Produced files are readable by their owner only, hence `--user` when the files land on the host. The image prepares `/data` for its user, so a new volume there is writable. The service accepts jobs for files below its roots and keeps analyses, results and files in its store until the caller has fetched them:

```sh
curl --request POST --data '{"path": "/media/photo.jpg", "recipe": {"widths": [640, 1280]}}' http://localhost:8080/jobs
curl http://localhost:8080/jobs/<id>
curl http://localhost:8080/media/<sha256>
curl --output photo-640.avif http://localhost:8080/media/<sha256>/files/<recipe>/default-640.avif
curl --request DELETE http://localhost:8080/media/<sha256>/results/<recipe>
```

Data the caller does not delete goes 24 hours after its job ended.

### One service for several projects

Without a shared folder, each project uploads its files with a token. The service gets only the SHA-256 of the token:

```sh
TOKEN="$(openssl rand -hex 32)"
HASH="$(printf %s "$TOKEN" | sha256sum | cut -d ' ' -f 1)"
docker run --rm --volume lean-media:/data --publish 127.0.0.1:8080:8080 \
  lean-media serve --token "website:$HASH" --store /data
```

The project asks for a job with the hash of the file and uploads the file only if the answer is 404:

```sh
SHA="$(sha256sum photo.jpg | cut -d ' ' -f 1)"
curl --header "Authorization: Bearer $TOKEN" --data '{"sha256": "'"$SHA"'", "recipe": {"widths": [640]}}' http://localhost:8080/jobs
curl --header "Authorization: Bearer $TOKEN" --upload-file photo.jpg "http://localhost:8080/media/$SHA/original"
```

Projects do not see each other, and their jobs take turns. An upload goes once its jobs have ended. The service speaks plain HTTP, so put a proxy with TLS in front of it outside a trusted network; the proxy must allow large bodies and should pass them on without storing them first. The [specification](docs/spec.md#projects) lists limits and errors.

A service with little memory needs lower limits than the defaults, which suit a machine of its own. Large images are the decisive part: `--workers 1`, `--max-pixels` and `--max-image-bytes` bound them. Put the temporary directory on a disk, as it holds uncompressed images.

`lean-media tools` lists every tool with its version and checks that it runs; `GET /health` answers 503 while a tool fails.

## Development

lean-media is written in Go without third-party modules. The tests replace the tools with a scripted double, so they run without the image:

```sh
go test -race ./...
```

The integration tests carry the build tag `integration` and run the real tools in the image. To build the image and run them in it:

```sh
docker build -t lean-media:dev .
CGO_ENABLED=0 go test -c -tags integration -o .lean-media/integration.test ./internal/cli
docker run --rm --network none --read-only --tmpfs /tmp \
  -v "$PWD/.lean-media/integration.test:/usr/local/bin/integration.test:ro" \
  -v "$PWD/internal/cli/testdata:/var/lib/lean-media/testdata:ro" \
  --entrypoint integration.test lean-media:dev -test.v
```

## License

lean-media is licensed under the [MIT License](LICENSE.md). The image contains third-party programs under their own licenses; the specification lists them. Copyleft parts and the source of the version in the image:

- pngquant 3.0.3, GPL-3.0-or-later: the Alpine 3.25 package, source in the Alpine `aports` repository and at <https://github.com/kornelski/pngquant/tree/3.0.3>
- libvips 8.19.0 and FFmpeg 9.1 (a minimal build), LGPL-2.1-or-later: built from the release archives named with their SHA-256 in the [Dockerfile](Dockerfile), which also holds the build configuration
- busybox, glib, libexif and further parts of the Alpine base, GPL-2.0 or LGPL: the Alpine 3.25 packages, source in the Alpine `aports` repository

The image holds the license text of every part, the Alpine packages, npm packages, Go modules and Rust crates included, and the list of sources in `/usr/share/licenses`, together with a written offer: on request, the maintainer provides the complete corresponding source of every part under the GPL or the LGPL for at least three years after the last distribution of an image version. `/usr/local/share/sbom` names the parts built from source for the SBOM of the image.

Copyright 2026 [tollwerk GmbH](https://tollwerk.de) and [Joschi Kuphal](https://jkphl.is)
