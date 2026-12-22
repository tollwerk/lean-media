// Package mp4 reads the top-level boxes of an ISO base media file (MP4, M4A,
// M4V, MOV) and moves its index (moov) in front of the media data, so a
// browser can start playback without reading the end of the file first.
package mp4

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
)

// Position tells where the index of a file lies.
type Position string

// Positions of the index.
const (
	Front Position = "front"
	End   Position = "end"
	None  Position = "none"
)

const (
	headerSize      = 8
	largeHeaderSize = 16
	fullBoxHeader   = 4
	// maxIndexSize bounds the index read into memory.
	maxIndexSize = 256 << 20
	// maxBoxes bounds the top-level boxes; fragmented files have one pair per fragment.
	maxBoxes = 100_000
)

// Errors of Faststart.
var (
	ErrNoIndex         = errors.New("mp4: no moov box")
	ErrAlreadyFront    = errors.New("mp4: index is already in front of the media data")
	ErrCompressedIndex = errors.New("mp4: compressed index (cmov) is not supported")
	ErrOffsetOverflow  = errors.New("mp4: a chunk offset would exceed 32 bits")
	ErrMalformed       = errors.New("mp4: malformed box")
)

// Box is one top-level box.
type Box struct {
	Type   string
	Offset int64
	Size   int64
}

// Boxes lists the top-level boxes of a file of the given size. On a broken
// box it returns the boxes before it together with the error.
func Boxes(r io.ReaderAt, size int64) ([]Box, error) {
	var boxes []Box
	for offset := int64(0); offset < size; {
		if len(boxes) == maxBoxes {
			return boxes, fmt.Errorf("%w: more than %d boxes", ErrMalformed, maxBoxes)
		}
		box, err := readHeader(r, offset, size)
		if err != nil {
			return boxes, err
		}
		boxes = append(boxes, box)
		offset += box.Size
	}

	return boxes, nil
}

func readHeader(r io.ReaderAt, offset, fileSize int64) (Box, error) {
	var head [largeHeaderSize]byte
	if _, err := r.ReadAt(head[:headerSize], offset); err != nil {
		return Box{}, fmt.Errorf("%w at %d: %w", ErrMalformed, offset, err)
	}
	size := int64(binary.BigEndian.Uint32(head[:4]))
	header := int64(headerSize)
	switch size {
	case 0:
		size = fileSize - offset
	case 1:
		if _, err := r.ReadAt(head[headerSize:], offset+headerSize); err != nil {
			return Box{}, fmt.Errorf("%w at %d: %w", ErrMalformed, offset, err)
		}
		large := binary.BigEndian.Uint64(head[headerSize:])
		if large > math.MaxInt64 {
			return Box{}, fmt.Errorf("%w at %d: size out of range", ErrMalformed, offset)
		}
		size = int64(large)
		header = largeHeaderSize
	}
	if size < header || offset+size > fileSize {
		return Box{}, fmt.Errorf("%w at %d: size %d", ErrMalformed, offset, size)
	}

	return Box{Type: string(head[4:8]), Offset: offset, Size: size}, nil
}

// IndexPosition tells whether the index lies before the first media data.
func IndexPosition(boxes []Box) Position {
	seenData := false
	for _, b := range boxes {
		switch b.Type {
		case "mdat":
			seenData = true
		case "moov":
			if seenData {
				return End
			}

			return Front
		}
	}

	return None
}

// Faststart writes the file with its index moved in front of the first media
// data and every chunk offset adjusted. The media data is copied unchanged,
// and so are bytes after the last box that form no box.
func Faststart(r io.ReaderAt, size int64, w io.Writer) error {
	boxes, err := Boxes(r, size)
	if err != nil && IndexPosition(boxes) == None {
		return err
	}
	switch IndexPosition(boxes) {
	case None:
		return ErrNoIndex
	case Front:
		return ErrAlreadyFront
	case End:
	}

	firstData, moov := -1, -1
	for i, b := range boxes {
		if b.Type == "mdat" && firstData < 0 {
			firstData = i
		}
		if b.Type == "moov" {
			if moov >= 0 {
				return fmt.Errorf("%w: more than one index", ErrMalformed)
			}
			moov = i
		}
	}
	index := boxes[moov]
	if index.Size > maxIndexSize {
		return fmt.Errorf("%w: index of %d bytes is too large", ErrMalformed, index.Size)
	}
	data := make([]byte, index.Size)
	if _, err := r.ReadAt(data, index.Offset); err != nil {
		return fmt.Errorf("mp4: read index: %w", err)
	}
	if binary.BigEndian.Uint32(data) == 0 {
		// a size of zero means "to the end of the file", which no longer holds in front
		return fmt.Errorf("%w: index without a size", ErrMalformed)
	}
	shift := shiftFunc(boxes[firstData].Offset, index.Offset, index.Size)
	if err := patch(data, headerLength(data), "moov", shift); err != nil {
		return err
	}

	for i, b := range boxes {
		if i == moov {
			continue
		}
		if i == firstData {
			if _, err := w.Write(data); err != nil {
				return fmt.Errorf("mp4: write index: %w", err)
			}
		}
		if _, err := io.Copy(w, io.NewSectionReader(r, b.Offset, b.Size)); err != nil {
			return fmt.Errorf("mp4: copy %s: %w", b.Type, err)
		}
	}
	last := boxes[len(boxes)-1]
	if tail := last.Offset + last.Size; tail < size {
		if _, err := io.Copy(w, io.NewSectionReader(r, tail, size-tail)); err != nil {
			return fmt.Errorf("mp4: copy trailing bytes: %w", err)
		}
	}

	return nil
}

// shiftFunc moves every offset that pointed between the first media data and
// the old index by the size of the index; everything else keeps its place.
func shiftFunc(firstData, indexOffset, indexSize int64) func(uint64) uint64 {
	from, to, by := unsigned(firstData), unsigned(indexOffset), unsigned(indexSize)

	return func(o uint64) uint64 {
		if o >= from && o < to {
			return o + by
		}

		return o
	}
}

// unsigned converts a position or size, which is never negative.
func unsigned(v int64) uint64 {
	if v < 0 {
		return 0
	}

	return uint64(v)
}

// headerLength returns the header length of the box starting at b[0].
func headerLength(b []byte) int {
	if binary.BigEndian.Uint32(b[:4]) == 1 {
		return largeHeaderSize
	}

	return headerSize
}

// children maps each box on the way from moov to the chunk offset tables to
// the container below it; only this path is walked, so nesting stays five deep.
var children = map[string]string{"moov": "trak", "trak": "mdia", "mdia": "minf", "minf": "stbl"}

// patch walks the children of the container box of type parent held in b,
// starting after its header.
func patch(b []byte, start int, parent string, shift func(uint64) uint64) error {
	for pos := start; pos < len(b); {
		if len(b)-pos < headerSize {
			return fmt.Errorf("%w: truncated child box", ErrMalformed)
		}
		size := int(binary.BigEndian.Uint32(b[pos : pos+4]))
		kind := string(b[pos+4 : pos+8])
		head := headerSize
		if size == 1 {
			if len(b)-pos < largeHeaderSize {
				return fmt.Errorf("%w: truncated child box", ErrMalformed)
			}
			large := binary.BigEndian.Uint64(b[pos+8 : pos+16])
			if large > maxIndexSize {
				return fmt.Errorf("%w: child box %s too large", ErrMalformed, kind)
			}
			size = int(large)
			head = largeHeaderSize
		}
		if size < head || pos+size > len(b) {
			return fmt.Errorf("%w: child box %s of %d bytes", ErrMalformed, kind, size)
		}
		box := b[pos : pos+size]
		var err error
		switch {
		case kind == "cmov":
			err = ErrCompressedIndex
		case kind == children[parent]:
			err = patch(box, head, kind, shift)
		case parent == "stbl" && kind == "stco":
			err = patchTable(box[head:], 4, shift)
		case parent == "stbl" && kind == "co64":
			err = patchTable(box[head:], 8, shift)
		}
		if err != nil {
			return err
		}
		pos += size
	}

	return nil
}

// patchTable rewrites a chunk offset table: version and flags, entry count, entries.
func patchTable(b []byte, width int, shift func(uint64) uint64) error {
	if len(b) < fullBoxHeader+4 {
		return fmt.Errorf("%w: chunk offset table too short", ErrMalformed)
	}
	count := int(binary.BigEndian.Uint32(b[fullBoxHeader : fullBoxHeader+4]))
	entries := b[fullBoxHeader+4:]
	if count > len(entries)/width {
		return fmt.Errorf("%w: chunk offset table holds fewer entries than it claims", ErrMalformed)
	}
	for i := range count {
		e := entries[i*width : (i+1)*width]
		if width == 4 {
			o := shift(uint64(binary.BigEndian.Uint32(e)))
			if o > math.MaxUint32 {
				return ErrOffsetOverflow
			}
			binary.BigEndian.PutUint32(e, uint32(o))
			continue
		}
		binary.BigEndian.PutUint64(e, shift(binary.BigEndian.Uint64(e)))
	}

	return nil
}
