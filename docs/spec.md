# lean-media specification

Status: approved by the maintainer on 22 December 2026, last extended on 2 January 2027. This document is binding: code that disagrees with it is wrong, or the specification changes first.

lean-media analyzes a medium (image, vector graphic, video, audio) and produces the smallest files that keep a defined perceived quality. It is a command line tool and an HTTP service in one program. It knows no CMS and no web framework; TYPO3 uses it through `tw-base`.

## Goals

- **Smallest delivery:** For every requested size and crop of an image, lean-media tries every suitable format at the lowest setting that reaches the quality target and keeps only the candidates smaller than the optimized fallback, ordered by size.
- **Everything it learns is available:** `info` returns the analysis of a medium and every variant computed for it, with properties, scores, tools and the reasons for rejected candidates.
- **Never changes its input.** Results are new files. Deciding to replace an original, for example a reordered MP4, is up to the caller.
- **Small and closed:** one static Go program without third-party Go modules, in an image with only the encoders it calls. The service opens no connection to the outside.

## Non-goals

- User interfaces and delivery of the files to browsers; the caller does that. Accounts, roles and encryption of the connection: the service knows one kind of token per project, and a reverse proxy supplies TLS.
- Transcoding video or audio to other codecs. An animated GIF becomes a video on request, see [Video of an animation](#video-of-an-animation).
- Editing images beyond crop and scale.

## Terms

| Term | Meaning |
| --- | --- |
| Medium | one input file, identified by the SHA-256 of its content |
| Analysis | the properties of a medium, independent of any request |
| Recipe | what to produce: crops, widths, formats, quality target, preview |
| Rendition | one crop at one width |
| Candidate | one encoding of a rendition in one format and setting |
| Variant | a candidate that won: smaller than the fallback and at or above the quality target |
| Fallback | the rendition in the format every browser shows (JPEG, PNG, GIF or SVG), itself optimized; for an animation the unchanged input |
| Preview | a small SVG made of geometric shapes that stands in for an image while it loads |
| Store | the directory where lean-media keeps analyses, results and files until the caller has fetched them |
| Project | a caller of the service with a token and an area of its own in the store |
| Original | the uploaded input file of a project, kept until its jobs have ended |

## Media and what lean-media does with them

| Kind | Input formats | Fallback | Candidates | Preview |
| --- | --- | --- | --- | --- |
| Photo | JPEG always; PNG, WebP, AVIF, JPEG XL without transparency and with more than 256 colors | JPEG with jpegli | AVIF, JPEG XL, WebP (lossy) | yes |
| Graphic | PNG, GIF (single frame), WebP, AVIF, JPEG XL with transparency or at most 256 colors | PNG with oxipng, or PNG8 with pngquant if it reaches the target | AVIF, JPEG XL lossless and lossy, WebP lossless and lossy, PNG8 | only without transparency |
| Animation | GIF, PNG (APNG), WebP, AVIF (image sequence) and JPEG XL with several frames | the input unchanged | GIF, on request: a silent video in AV1 and VP9 | no |
| Vector graphic | SVG | SVG with SVGO; the input unchanged if SVGO fails or does not shrink it | none | no |
| Video | MP4, MOV, M4V, WebM, OGV | none | MP4 family: the file with its index (`moov`) moved to the front, if it is at the end | no |
| Audio | MP3, M4A, OGG, WAV | none | M4A: as for MP4 | no |

A photo with transparency counts as a graphic. A single transparent pixel counts as transparency. A JPEG is always a photo: it has no transparency, and a black-and-white photo has at most 256 shades of gray. HEIC and the other image formats of the HEIF family are not supported.

## Quality target

- **Measure:** SSIMULACRA 2 between the rendition decoded from the candidate and the rendition before encoding.
- **Default target for photos:** the score of the same rendition encoded as JPEG with libjpeg-turbo at quality 85, the output of TYPO3 and most CMS. lean-media computes this reference for every rendition.
- **Default target for graphics:** a fixed score of 90 (provisional). Lossless candidates always reach it.
- **Search:** for each lossy candidate a bisection over the quality setting of the encoder finds the lowest setting that reaches the target. For AVIF the bisection runs at speed 6; a search step by step from its result then finds the lowest setting at speed 3, which saves about 10 % at the same score. If speed 3 fails or saves nothing, the file of speed 6 stays.
- A recipe may set its own target score for photos. Graphics keep theirs, as their text and lines show every loss.
- **Small renditions:** SSIMULACRA 2 needs at least 8 × 8 pixels. A rendition with an edge under 8 pixels gets only its fallback, without measurement: a photo as JPEG with jpegli at quality 85, a graphic losslessly with oxipng. Every candidate format of the recipe is rejected as `too small to measure`.

## Video of an animation

With `video` in the recipe, an animated GIF also becomes a silent video in two formats: AV1 in MP4 with libaom and VP9 in WebM with libvpx. The smaller file comes first, so a caller offers them in the order of the report and lets the browser choose.

- **Size:** at most as wide as `video` says, never enlarged, both edges rounded to even numbers. The video shows the whole image; crops and widths of the recipe do not apply.
- **Quality:** fixed, CRF 24 for AV1 and CRF 22 for VP9. The maintainer chose both by eye on the animations of tollwerk.de, AV1 on files of SVT-AV1 with CRF 30; CRF 24 of libaom scores the same or better on average, and libaom keeps the time of the last frame, which SVT-AV1 loses. SSIMULACRA 2 rates single images and judges the coarse grid of dots of a GIF as detail, so no search runs.
- **Frames:** every frame keeps its time, the last one included. The video holds no loop; repeating it is up to the caller.
- **Transparency:** transparent pixels become white.
- **No gain:** a video that is not smaller than the GIF is rejected as `larger than fallback`. A failed encoder is rejected as `tool failed` and does not fail the job.

## Recipe

```json
{
  "crops": [{"name": "default", "x": 0, "y": 0, "width": 1, "height": 1}],
  "widths": [512, 672, 1024, 1200],
  "formats": ["jxl", "avif", "webp", "png8"],
  "target": null,
  "preview": true,
  "upscale": false,
  "video": 1200
}
```

- **Crops** are relative to the image (0 to 1), as TYPO3 stores them. Each crop has a name unique in the recipe.
- **Widths** in pixels. A width above the width of the crop is skipped unless `upscale` is true; the full width of the crop then takes its place. A recipe without widths gets the full width alone. A crop wider than every requested width gets no rendition in its full width, as the largest requested width is the widest the caller shows.
- **Formats** limit the candidates (`jxl`, `avif`, `webp`, `png8`); the default is all of them. The fallback is always produced.
- **Target** overrides the default quality target of photos.
- **Preview** asks for the preview of a photo or an opaque graphic; the default is true.
- **Video** asks for the video of an animated GIF and is its largest width in pixels; without it there is none. It has no effect on other media.
- Two recipes with the same values are the same recipe: lean-media identifies a recipe by the SHA-256 of its normalized form, with sorted widths and formats. Missing and empty widths are the same.

## Command line

```text
lean-media info <file>                  print the analysis and every stored result as JSON
lean-media optimize <file> [options]    compute variants and print the result as JSON
    --recipe <file.json>                recipe; default: one crop, the full width, all formats
    --width <px>                        shortcut for one width, may repeat
    --out <dir>                         write the files here instead of into the store
lean-media faststart <file> <out>       write the MP4 with its index at the front
lean-media serve [options]              run the HTTP service
    --listen <addr>                     default :8080
    --root <dir>                        directory whose files requests may name, may repeat
    --token <project>:<sha256>          project and the SHA-256 of its token, may repeat
    --max-original-bytes <n>            originals per project, default 10737418240, 0: no limit
lean-media tools                        print every tool with its version and a self-test result
lean-media version
```

Common options: `--store <dir>` (default `./.lean-media`), `--workers <n>` (default: number of CPUs), `--timeout <duration>` per tool call (default 5m), and the limits `--max-pixels`, `--max-bytes`, `--max-image-bytes` and `--max-duration`. For `--workers` 0 means the number of CPUs, for `--max-image-bytes` the default of 256 MB; for `--timeout` and the other limits 0 means no limit. Every common option and the options of `serve` have an environment variable `LEAN_MEDIA_<NAME>`, for example `LEAN_MEDIA_MAX_PIXELS`; several roots are separated by `:`. Several tokens in `LEAN_MEDIA_TOKEN` are separated by a comma. An invalid or negative value or an empty root is wrong usage. `serve` needs either roots or tokens; both together, or neither, are wrong usage.

Paths may be relative to the current directory. `faststart` keeps `--max-bytes`. It writes nothing and ends with 0 when the index already lies at the front.

Exit codes: 0 success, 1 the medium could not be processed, 2 wrong usage, 3 a required tool is missing or failed its self-test. `optimize` runs the self-test of every tool before it starts.

## HTTP service

All bodies are JSON, except for the files themselves. The service gets its media in one of two ways:

- **With `--root`,** a request names a file below one of the configured roots, which callers share with the service as a volume. There are no uploads and no tokens; the service ignores an `Authorization` header.
- **With `--token`,** a project uploads its files and names them by their hash, see [Projects](#projects).

| Method and path | Purpose |
| --- | --- |
| `POST /jobs` | with `--root`: queue a job: `{"path": "...", "recipe": {...}}`; answers `202` with the job and the hash of the medium |
| `PUT /media/{sha256}/original` | with `--token`: upload a file; `201`, or `204` if the project has it already |
| `POST /jobs` | with `--token`: queue a job: `{"sha256": "...", "recipe": {...}}`; answers `202` with the job |
| `GET /jobs/{id}` | state of a job: `queued`, `running`, `done`, `failed` |
| `GET /media/{sha256}` | the same document as `lean-media info` |
| `GET /media/{sha256}/files/{recipe}/{file}` | one produced file of a result; file names repeat across recipes |
| `DELETE /media/{sha256}/results/{recipe}` | the caller has fetched the files: delete the result with its files and finished jobs, and the analysis of the medium once it has no result left; `204`, or `404` for an unknown result |
| `GET /tools` | the same document as `lean-media tools` |
| `GET /health` | `200` when every tool passed its self-test, else `503` with the failing tools |

- Jobs run in a pool of `--workers`. Queued and running jobs survive a restart: their state lives in the store. A job counts its starts as `starts`; a job that the service did not finish in three starts, because the process ended each time, fails. An orderly stop does not count.
- The same medium with the same recipe is computed once; a second job returns the stored result.
- A request for the same file, content and recipe as an unfinished job gets that job, with its place in the queue, instead of a second one. Callers that share a job may find it gone (`404`) once one of them has deleted the result; they submit the file again.
- Paths are cleaned and must resolve below a root, also after following symbolic links; otherwise `403` with always the same answer, also for a missing file, so it reveals nothing about files outside the roots. A path below a root that names no regular file, such as a directory or a named pipe, is refused with `400`. A job resolves its path again when it starts.
- A file above `--max-bytes` is refused with `413`. Produced files are served with `X-Content-Type-Options: nosniff` and a `Content-Security-Policy` that lets no SVG run scripts.
- `serve` checks at its start that it can write to the store and ends with exit code 1 otherwise.

### Retention

The store keeps data only as long as the caller needs it. The caller fetches the files of a result and then deletes it with `DELETE`. Data nobody deletes goes 24 hours after the end of its job: the finished job, the result with its files and the analysis of a medium without results. A job that returns a stored result starts its 24 hours again. The service checks at its start and every hour. Working directories go at the end of every job, also after an error; those of an ended process go at the next start of `serve`.

### Projects

With `--token`, several projects share one service without seeing each other. Everything said about the HTTP service also holds here, except for roots and paths.

#### Token

- Every request except `GET /health` carries `Authorization: Bearer <token>`. The token alone determines the project.
- The service knows only the SHA-256 of a token. It compares hashes in constant time and never logs a token. A hash without salt is safe only for a random token: it consists of at least 32 random bytes, for example from `openssl rand -hex 32`.
- The name of a project consists of lowercase letters, digits and `-`, starts with a letter or digit and has at most 64 characters. A project may have several tokens, so that a new one can replace the old one without a pause. The same hash for two projects, a malformed name or a malformed hash is wrong usage.
- The service speaks plain HTTP. Outside a trusted network, a reverse proxy supplies TLS, as the token is otherwise readable on its way.

#### Upload

- The body of `PUT /media/{sha256}/original` is the unchanged file, and the path names the SHA-256 of its content. `Content-Length` is required.
- The service writes the file under a temporary name while it computes the hash. A file with another hash is discarded. An original appears complete in one rename, so a job never sees half of one.
- An upload that ends early, brings no data for 60 seconds or stays below 64 KB per second on average is discarded. There is no resumption; the caller sends the file again.
- If the project already has the original, it stays as it is, with its time of arrival.
- A file above `--max-bytes` is refused. All originals of a project, including uploads in progress, have at most `--max-original-bytes`; beyond that, the service refuses further uploads until jobs have ended. A project has at most 16 uploads in progress and 4096 originals.
- The service does not ask for the name of the file, because a name can hold personal data. In the info document, `file.name` is `original`; a faststart copy therefore always has the extension `.mp4`.

#### Jobs

- A caller first submits the job and uploads the file only after a `404`. If the result is stored already, the job is `done` at once, also without the original.
- A job has no `path`. A request for the same medium and recipe as an unfinished job of the project gets that job. Repeated requests for a stored result get one and the same job.
- A job shows its recipe as `spec` in the normalized form.
- A recipe has at most 20 crops, 50 widths and 200 renditions, as crops times widths, and the body of the request at most 64 KB. A job that takes longer than an hour fails.
- The store holds at most 10,000 jobs of a project, finished ones included.
- The results of a project have the same limit as its originals, `--max-original-bytes`, counted on their own. Once they reach it, the jobs of the project wait until it has deleted results or they expire; other projects go on.

#### Separate areas

- Every project has its own area in the store for originals, analyses, results, files and jobs. Requests reach only the area of their project.
- Data of another project gets the same `404` as data that does not exist. The same medium in two projects is uploaded and computed twice, so neither the answer nor its speed reveals the files of another project.
- With tokens, the service runs as one process per store.
- The tools of all projects run as the same user. A flaw in a decoder could therefore reach the data of every project; projects that do not trust each other need services of their own.

#### Turns

- Projects with waiting jobs take turns: after each start of a job, the next project follows. Within a project, the oldest job comes first.
- A running job is not interrupted. A project without waiting jobs is skipped and gains no advance for later.
- At most 4096 jobs per project wait at the same time.
- After a restart, the waiting jobs keep their order within the project; the turns start anew.

#### Retention of originals

- An original goes as soon as its last unfinished job has ended, whether done or failed.
- It goes at the latest 24 hours after its arrival, also without any job. Its waiting jobs go with it, and a request for them gets `404`; the caller then submits the job and uploads the file again. A running job keeps its original until the job ends. The service checks at its start and every minute.
- Results and analyses follow [Retention](#retention). A faststart copy and the fallback of an animation keep the metadata of the original, location included, until the result goes.
- If a project no longer has a token, its jobs no longer run, and all its data goes after the same 24 hours. The same holds for data of a former use with `--root`.
- Working directories and uploads of an ended process go within minutes after the next start.

#### Connections

- A request header has at most 16 KB, an idle connection ends after a minute, and the body of a request other than an upload has 30 seconds to arrive. An answer whose receiver takes no data for 60 seconds ends.
- The service does not limit the number of connections; the proxy in front of it does.
- Requests without a valid token are logged as a number, at most once a minute.

#### Errors

Every error has the body `{"error": "..."}`. No answer names another project or a directory of the host; `store` and `temp` stand for those of the service.

| Status | Cause | Remedy for the caller |
| --- | --- | --- |
| `400` | malformed hash, body or recipe; a recipe above the limits; `path` instead of `sha256` | correct the request |
| `401` | missing, malformed or unknown token, always with the same answer and `WWW-Authenticate: Bearer` | correct the token, then repeat |
| `404` | unknown job, result or file; for `POST /jobs`: the original is missing | for `POST /jobs`: upload, then repeat |
| `408` | the upload ended early or was too slow; nothing is stored | send the file again |
| `411` | upload without `Content-Length` | send the length |
| `413` | file above `--max-bytes`, or above `--max-original-bytes` on its own | none, the file stays refused |
| `422` | the uploaded content has another hash; nothing is stored | compute the hash again, then repeat |
| `429` | too many jobs, uploads, originals or bytes of originals in this project | repeat later |
| `500`, `503` | failure of the service, such as a full disk | repeat later |

The service checks the token before it reads the body. With tokens it never answers `403`; that status comes from a proxy in front of it and says nothing about the medium.

## Info document

```json
{
  "sha256": "9f2c…",
  "file": {"name": "team-2025.jpg", "bytes": 482113, "mime": "image/jpeg"},
  "analysis": {
    "kind": "photo",
    "format": "jpeg",
    "width": 2400, "height": 1800,
    "frames": 1,
    "bitDepth": 8,
    "colorSpace": "rgb",
    "iccProfile": "sRGB IEC61966-2.1",
    "transparency": false,
    "colors": ">256",
    "metadata": {"exif": true, "xmp": false, "gps": true, "orientation": 1}
  },
  "results": [{
    "recipe": "4b1e…",
    "created": "2026-12-22T14:03:11Z",
    "target": {"measure": "ssimulacra2", "source": "jpeg-q85-reference"},
    "renditions": [{
      "crop": "default", "width": 1024, "height": 768, "target": 80.4,
      "fallback": {"file": "default-1024.jpg", "format": "jpeg", "bytes": 98211, "score": 80.9, "tool": "cjpegli 0.12.0-c7d342c2", "setting": "q78"},
      "variants": [
        {"file": "default-1024.avif", "format": "avif", "bytes": 61002, "score": 80.5, "tool": "avifenc 1.4.1", "setting": "q58"},
        {"file": "default-1024.jxl", "format": "jxl", "bytes": 70930, "score": 80.6, "tool": "cjxl 0.11.2", "setting": "q72"}
      ],
      "rejected": [
        {"format": "webp", "bytes": 99870, "score": 80.4, "reason": "larger than fallback"}
      ]
    }],
    "preview": {"file": "preview.svg", "bytes": 1388, "shapes": 20},
    "errors": []
  }]
}
```

- `variants` are ordered by `bytes`, smallest first, with at most one per format. The caller lists them in this order in a `picture` element, followed by the fallback.
- With the reference target of photos, each rendition carries the score of its own JPEG reference as `target`; a fixed target, from the recipe for photos or the default for graphics, stands in `results[].target.score`.
- `colorSpace` is the color model of the input: `rgb`, `gray` or `cmyk`. `iccProfile` is the description of an embedded profile.
- `errors` lists every failed tool call with the tool, its exit code and the last lines of its error output. A failed candidate never fails the job; a failed fallback does.
- For video and audio, `analysis` holds container, duration, bit rate and streams with codec, size, frame rate, sample rate and channels; for the MP4 family also `index` (`front`, `end` or `none`). `results` then holds the faststart file as `faststart` if one was needed; it keeps the extension `.mp4`, `.m4v`, `.m4a` or `.mov` of the input, any other becomes `.mp4`. A vector graphic has its SVGO result as `vector`, an animation one rendition whose fallback is the unchanged input in its own format. The videos of an animated GIF are in `video`, with `width`, `height`, `variants` ordered by `bytes` and `rejected`; the files are `video-<width>.mp4` and `video-<width>.webm`, their formats `av1` and `vp9`.
- `frames` is the number of frames; it is missing for an animated JPEG XL, whose frames only a decoder counts. `bitDepth` comes from the header of the file; for AVIF and JPEG XL it is missing when the header does not tell it.
- `metadata` stands for JPEG, PNG and WebP; for the other formats it is missing, because lean-media does not read their metadata.
- The schema lives in `docs/info.schema.json` and is versioned with the program.

## Metadata

- Renditions, variants, previews and the videos of an animation carry no metadata: no EXIF, no XMP, no GPS. Colors are converted to sRGB and the profile is dropped, like TYPO3 does.
- Files that keep the input or only reorder it keep its metadata, location included: an animation, the SVG when SVGO fails or does not shrink it, and the faststart copy.
- The input keeps everything, location included. No output file ever replaces the input; lean-media refuses an output name that is the input itself.

## Tools in the image

| Tool | Use | License | Installed size |
| --- | --- | --- | --- |
| cjpegli (jpegli, a commit, built from source) | JPEG | BSD-3-Clause | 1 MB |
| cjxl, djxl, ssimulacra2 (libjxl 0.13.0, built from source) | JPEG XL, quality measure | BSD-3-Clause | 8 MB |
| avifenc (libavif 1.4.2, built from source without libyuv), avifdec (Alpine package) | AVIF | BSD-2-Clause | 16 MB |
| cwebp, dwebp (libwebp) | WebP | BSD-3-Clause | 1.8 MB |
| oxipng | lossless PNG | MIT | 1.2 MB |
| pngquant (libimagequant) | PNG8 | GPL-3.0 | 1.3 MB |
| SVGO 4 on Node.js | SVG | MIT | 67 MB |
| primitive | preview | MIT | to be measured |
| libvips, minimal build: JPEG, PNG, GIF, WebP, lcms, highway | decode, crop, scale, convert to sRGB | LGPL-2.1 | to be measured; the Alpine package with all loaders is 61 MB |
| ffmpeg and ffprobe, minimal build: GIF decoder, scaler, the encoders below, demuxers and parsers | video of an animation; analysis of video and audio | LGPL-2.1 | 5.7 MB without the encoders; the Alpine package of ffmpeg is 133 MB |
| libaom, libvpx | encoders of ffmpeg for AV1 and VP9 | BSD-2-Clause, BSD-3-Clause | libaom comes with libavif; libvpx 3.3 MB |

Sizes measured on 22 December 2026 as installed size of the Alpine 3.24 packages, except where marked. The image is built FROM Alpine, runs as an unprivileged user and has a self-test that calls every tool once.

Moving the index of an MP4 needs no tool: lean-media rewrites the box order and the chunk offsets itself.

## Limits and safety

- Images above 100 megapixels, files above 4 GB and media longer than 4 hours are refused (configurable). Images and SVG above `--max-image-bytes`, 256 MB by default, are refused as well, because lean-media reads them into memory. The size of WebP, AVIF and JPEG XL is read from their header before any decoder runs, and every rendition, also an enlarged one, stays within the pixel limit.
- Crop names consist of letters, digits, `-` and `_`, start with a letter or digit and have at most 64 characters, so they are safe in file names and URLs.
- A file that changes while lean-media works on it fails the job, so no result is stored under a hash it does not belong to. lean-media opens the input once; it hashes images and vector graphics while it copies them into the working directory, and the tools read only this copy under a fixed name. Video and audio stay in place; lean-media reads their boxes from the opened file and compares size, modification time and change time at the end. A rewrite of the same size within one tick of the file system clock escapes this comparison; for images and vector graphics it does no harm, since the tools read only the hashed copy.
- Every tool runs without a shell, with fixed arguments, a timeout and the working directory of its job as current and temporary directory.
- The service opens files through their root, so a link placed after the check cannot lead outside. It does not wait on a named pipe.
- Without tokens, two processes may share a store: a result appears complete in one rename.
- The service binds to the internal network of its host; the image needs no network to work.

## Decisions

Approved by the maintainer on 22 December 2026:

- The command line, the HTTP endpoints and the info document as specified above.
- pngquant (GPL-3.0) is part of the image as a separate program; lean-media itself is MIT licensed.
- The image holds the license texts of the parts built for it, a list of sources and a written offer of the complete source of every part under the GPL or the LGPL in `/usr/share/licenses`.
- Minimal builds of libvips, with highway, and FFmpeg instead of the Alpine packages, to keep the image small.
- The build runs `apk upgrade`, so security updates of the Alpine base reach the image, at 7.4 MB and at the price of builds that are not identical bit for bit.
- Files that keep the input or only reorder it keep its metadata (see Metadata), as the original does.
- Grayscale images other than JPEG count as graphics, as the table of kinds says.
- Produced files are readable by their owner only (mode 0600); the caller fetches them over HTTP or runs as the same user.
- The default target for graphics is provisional: 90 has yet to be measured on real graphics.
- Animations in PNG, WebP, AVIF and JPEG XL stay unchanged like an animated GIF: one rendition, the input as fallback, no variants, no preview.
- Renditions with an edge under 8 pixels get only the fallback, without measurement (see Quality target).
- The image holds the license text of every part, the Alpine packages and the Rust crates of oxipng and pngquant included, and the texts of GPL-2.0, GPL-3.0 and LGPL-2.1.
- The store keeps nothing longer than needed: the caller deletes a fetched result, and data nobody deletes goes after 24 hours (see Retention).

Approved by the maintainer on 28 December 2026:

- Animated GIF becomes a video in AV1 and VP9 on request. No H.264: its encoder x264 is under the GPL, and its files are larger.

Approved by the maintainer on 1 January 2027, as part of the interface of version 1.0.0:

- American spelling throughout, as the shared lint configuration of the guidelines demands: the command is `optimize`, the fields are `colorSpace` and `colors`.
- A produced file is addressed by recipe and name, because the same name occurs in the results of several recipes.
- `metadata` is missing for GIF, AVIF and JPEG XL instead of reporting `false`.
- Environment variables exist for the common options and the options of `serve`, not for `--recipe`, `--width` and `--out`.

Approved by the maintainer on 2 January 2027, for version 1.1.0:

- Uploads, one token per project, separate areas, turns between projects and the retention of originals, as specified under [Projects](#projects).
- Roots and tokens exclude each other, because every project could otherwise read all files below the roots.

Provisional, 2 January 2027, to be confirmed by the maintainer, after a security review of version 1.1.0:

- The fixed limits of a project: 16 uploads, 4096 originals, 10,000 jobs, 64 KB per second, 20 crops, 50 widths, 200 renditions and an hour per job. They are estimates, far above the need of a website. With `--root` they do not apply, so the interface of version 1.0 stays.
- Results count for `--max-original-bytes` on their own, and a project at the limit waits instead of failing.
- The option `--max-image-bytes`; its default keeps the limit of version 1.0.
- The status `408` for an upload that breaks off, as `400` would read as a final refusal.

Provisional, 28 December 2026:

- libaom instead of SVT-AV1 for the video of an animation, with CRF 24 at the quality the maintainer chose.

Provisional, 22 December 2026, to be confirmed by the maintainer:

- A CycloneDX file in the image, `/usr/local/share/sbom/built-from-source.cdx.json`, names jpegli, libjxl, libavif, libvips and FFmpeg with version and purl, all but jpegli also with their CPE; the pipeline adds the SBOM cataloger of Syft with a variable, so the SBOM of the image lists them. The guidelines stay unchanged.
- lean-media copies images and vector graphics into the working directory while it hashes them and lets the tools read only the copy; video and audio, up to 4 GB, stay in place and are checked by their change time.
- A job that ended the service three times fails, and a path that names no regular file gets `400`.
- The tag of the image is the commit on branches and the Git tag on tag pipelines.
