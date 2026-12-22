package mp4_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"runtime/debug"
	"testing"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/mp4"
)

func box(kind string, payload ...[]byte) []byte {
	body := bytes.Join(payload, nil)
	b := make([]byte, 8, 8+len(body))
	binary.BigEndian.PutUint32(b, u32(8+len(body)))
	copy(b[4:], kind)

	return append(b, body...)
}

func largeBox(kind string, payload []byte) []byte {
	b := make([]byte, 16, 16+len(payload))
	binary.BigEndian.PutUint32(b, 1)
	copy(b[4:], kind)
	binary.BigEndian.PutUint64(b[8:], uint64(16+len(payload)))

	return append(b, payload...)
}

func table(kind string, offsets ...uint64) []byte {
	width := 4
	if kind == "co64" {
		width = 8
	}
	b := make([]byte, 8, 8+width*len(offsets))
	binary.BigEndian.PutUint32(b[4:], u32(len(offsets)))
	for _, o := range offsets {
		e := make([]byte, width)
		if width == 4 {
			binary.BigEndian.PutUint32(e, uint32(o&math.MaxUint32))
		} else {
			binary.BigEndian.PutUint64(e, o)
		}
		b = append(b, e...)
	}

	return box(kind, b)
}

func index(offsetTable []byte) []byte {
	return box("moov", box("mvhd", make([]byte, 8)), box("trak", box("mdia", box("minf", box("stbl", offsetTable)))))
}

// file returns ftyp, mdat with two chunks, then the index pointing at them.
func file(kind string) (data []byte, chunks [][]byte) {
	ftyp := box("ftyp", []byte("isom0000"))
	chunks = [][]byte{[]byte("first-chunk"), []byte("second-chunk")}
	mdatStart := uint64(len(ftyp)) + 8
	first, second := mdatStart, mdatStart+uint64(len(chunks[0]))
	mdat := box("mdat", chunks[0], chunks[1])
	data = bytes.Join([][]byte{ftyp, mdat, index(table(kind, first, second))}, nil)

	return data, chunks
}

func offsets(t *testing.T, data []byte, kind string) []uint64 {
	t.Helper()
	i := bytes.Index(data, []byte(kind))
	count := int(binary.BigEndian.Uint32(data[i+8:]))
	width := 4
	if kind == "co64" {
		width = 8
	}
	out := make([]uint64, 0, count)
	for n := range count {
		e := data[i+12+n*width:]
		if width == 4 {
			out = append(out, uint64(binary.BigEndian.Uint32(e)))
		} else {
			out = append(out, binary.BigEndian.Uint64(e))
		}
	}

	return out
}

func boxTypes(t *testing.T, data []byte) []string {
	t.Helper()
	boxes, err := mp4.Boxes(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	types := make([]string, 0, len(boxes))
	for _, b := range boxes {
		types = append(types, b.Type)
	}

	return types
}

func TestFaststartMovesTheIndexAndKeepsEveryChunkReachable(t *testing.T) {
	for _, kind := range []string{"stco", "co64"} {
		t.Run(kind, func(t *testing.T) {
			data, chunks := file(kind)
			var out bytes.Buffer
			if err := mp4.Faststart(bytes.NewReader(data), int64(len(data)), &out); err != nil {
				t.Fatal(err)
			}
			result := out.Bytes()
			if got := boxTypes(t, result); len(got) != 3 || got[1] != "moov" || got[2] != "mdat" {
				t.Fatalf("box order = %v", got)
			}
			if len(result) != len(data) {
				t.Fatalf("size changed from %d to %d", len(data), len(result))
			}
			for i, o := range offsets(t, result, kind) {
				if got := string(result[o : o+uint64(len(chunks[i]))]); got != string(chunks[i]) {
					t.Fatalf("chunk %d points at %q", i, got)
				}
			}
		})
	}
}

func TestIndexPositionTellsFrontEndAndNone(t *testing.T) {
	data, _ := file("stco")
	var front bytes.Buffer
	if err := mp4.Faststart(bytes.NewReader(data), int64(len(data)), &front); err != nil {
		t.Fatal(err)
	}
	cases := map[mp4.Position][]byte{
		mp4.End:   data,
		mp4.Front: front.Bytes(),
		mp4.None:  box("ftyp", []byte("isom")),
		"":        nil,
	}
	for want, input := range cases {
		if want == "" {
			continue
		}
		boxes, err := mp4.Boxes(bytes.NewReader(input), int64(len(input)))
		if err != nil {
			t.Fatal(err)
		}
		if got := mp4.IndexPosition(boxes); got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	}
	onlyIndex := index(table("stco"))
	boxes, err := mp4.Boxes(bytes.NewReader(onlyIndex), int64(len(onlyIndex)))
	if err != nil {
		t.Fatal(err)
	}
	if got := mp4.IndexPosition(boxes); got != mp4.Front {
		t.Fatalf("index without media data: got %s", got)
	}
}

func TestFaststartRefusesFilesItCannotImprove(t *testing.T) {
	data, _ := file("stco")
	var front bytes.Buffer
	if err := mp4.Faststart(bytes.NewReader(data), int64(len(data)), &front); err != nil {
		t.Fatal(err)
	}
	noIndex := box("ftyp", []byte("isom"))
	cases := []struct {
		want  error
		input []byte
	}{
		{mp4.ErrAlreadyFront, front.Bytes()},
		{mp4.ErrNoIndex, noIndex},
		{mp4.ErrCompressedIndex, bytes.Join([][]byte{box("ftyp"), box("mdat", []byte("x")), box("moov", box("cmov"))}, nil)},
		{mp4.ErrMalformed, []byte{0, 0, 0}},
	}
	for _, c := range cases {
		err := mp4.Faststart(bytes.NewReader(c.input), int64(len(c.input)), &bytes.Buffer{})
		if !errors.Is(err, c.want) {
			t.Fatalf("got %v, want %v", err, c.want)
		}
	}
}

// sparse is a file of the given size that holds head at its start and tail at
// its end and zeros between.
type sparse struct {
	head, tail []byte
	size       int64
}

func (s sparse) ReadAt(p []byte, off int64) (int, error) {
	for i := range p {
		pos := off + int64(i)
		switch {
		case pos < int64(len(s.head)):
			p[i] = s.head[pos]
		case pos >= s.size-int64(len(s.tail)):
			p[i] = s.tail[pos-(s.size-int64(len(s.tail)))]
		default:
			p[i] = 0
		}
	}

	return len(p), nil
}

func TestFaststartRefusesAnOffsetBeyond32Bits(t *testing.T) {
	ftyp := box("ftyp")
	const dataSize = math.MaxUint32 - 64
	mdatHead := make([]byte, 8)
	binary.BigEndian.PutUint32(mdatHead, dataSize)
	copy(mdatHead[4:], "mdat")
	moov := index(table("stco", dataSize-8))
	file := sparse{head: append(ftyp, mdatHead...), tail: moov, size: int64(len(ftyp)) + dataSize + int64(len(moov))}
	err := mp4.Faststart(file, file.size, &bytes.Buffer{})
	if !errors.Is(err, mp4.ErrOffsetOverflow) {
		t.Fatalf("got %v", err)
	}
}

func TestBoxesReadsLargeSizesAndBoxesToTheEnd(t *testing.T) {
	data := bytes.Join([][]byte{largeBox("ftyp", []byte("isom")), {0, 0, 0, 0, 'm', 'd', 'a', 't', 1, 2, 3}}, nil)
	boxes, err := mp4.Boxes(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if len(boxes) != 2 || boxes[0].Size != 20 || boxes[1].Size != 11 {
		t.Fatalf("boxes = %+v", boxes)
	}
}

func TestBoxesRejectsMalformedSizes(t *testing.T) {
	cases := [][]byte{
		{0, 0, 0, 4, 'f', 't', 'y', 'p'},
		{0, 0, 0, 99, 'f', 't', 'y', 'p'},
		{0, 0, 0, 1, 'f', 't', 'y', 'p', 0},
		{0, 0, 0, 1, 'f', 't', 'y', 'p', 0xff, 0, 0, 0, 0, 0, 0, 0},
	}
	for _, c := range cases {
		if _, err := mp4.Boxes(bytes.NewReader(c), int64(len(c))); !errors.Is(err, mp4.ErrMalformed) {
			t.Fatalf("%v: got %v", c, err)
		}
	}
}

func TestFaststartRejectsMalformedIndexes(t *testing.T) {
	ftyp, mdat := box("ftyp"), box("mdat", []byte("x"))
	truncatedChild := []byte{0, 0, 0, 12, 'm', 'o', 'o', 'v', 0, 0, 0, 9}
	childTooLarge := box("moov", []byte{0, 0, 0, 99, 't', 'r', 'a', 'k'})
	shortTable := index(box("stco", []byte{0, 0}))
	lyingTable := index(box("stco", []byte{0, 0, 0, 0, 0, 0, 0, 5}))
	largeChild := box("moov", []byte{0, 0, 0, 1, 't', 'r', 'a', 'k', 0, 0, 0, 0, 0, 0, 0, 99})
	truncatedLarge := box("moov", []byte{0, 0, 0, 1, 't', 'r', 'a', 'k', 0})
	sizeless := index(table("stco", 0))
	copy(sizeless, []byte{0, 0, 0, 0})
	twice := append(index(table("stco", 0)), index(table("stco", 0))...)
	for _, index := range [][]byte{truncatedChild, childTooLarge, shortTable, lyingTable, largeChild, truncatedLarge, sizeless, twice} {
		data := bytes.Join([][]byte{ftyp, mdat, index}, nil)
		if err := mp4.Faststart(bytes.NewReader(data), int64(len(data)), &bytes.Buffer{}); !errors.Is(err, mp4.ErrMalformed) {
			t.Fatalf("% x: got %v", index, err)
		}
	}
}

// u32 converts a length for a test fixture; fixtures are far below 4 GiB.
func u32(n int) uint32 {
	if n < 0 || n > math.MaxUint32 {
		panic("fixture too large")
	}

	return uint32(n)
}

func TestFaststartKeepsChunksInDataAfterTheIndex(t *testing.T) {
	ftyp := box("ftyp", []byte("isom0000"))
	first, second := []byte("first chunk"), []byte("second chunk")
	before := box("mdat", first)
	placeholder := index(table("stco", 0, 0))
	firstAt := uint64(len(ftyp) + 8)
	secondAt := uint64(len(ftyp)+len(before)+len(placeholder)) + 8
	moov := index(table("stco", firstAt, secondAt))
	data := bytes.Join([][]byte{ftyp, before, moov, box("mdat", second)}, nil)
	var out bytes.Buffer
	if err := mp4.Faststart(bytes.NewReader(data), int64(len(data)), &out); err != nil {
		t.Fatal(err)
	}
	result := out.Bytes()
	if got := boxTypes(t, result); len(got) != 4 || got[1] != "moov" {
		t.Fatalf("box order = %v", got)
	}
	for i, chunk := range [][]byte{first, second} {
		o := offsets(t, result, "stco")[i]
		if got := result[o : o+uint64(len(chunk))]; !bytes.Equal(got, chunk) {
			t.Fatalf("chunk %d points at %q", i, got)
		}
	}
}

func TestFaststartWalksOnlyThePathToTheOffsetTables(t *testing.T) {
	// deep nesting once ended the process with a stack overflow; a small stack
	// shows it with a file of one megabyte
	defer debug.SetMaxStack(debug.SetMaxStack(1 << 20))
	const depth = 1_000_000 / 8
	inner := box("stco", []byte{0, 0, 0, 0, 0, 0, 0, 5})
	nested := make([]byte, 0, depth*8+len(inner))
	for i := range depth {
		nested = binary.BigEndian.AppendUint32(nested, u32((depth-i)*8+len(inner)))
		nested = append(nested, "trak"...)
	}
	nested = append(nested, inner...)
	misplaced := box("moov", box("stco", []byte{0, 0, 0, 0, 0, 0, 0, 5}), box("trak", nested))
	data := bytes.Join([][]byte{box("ftyp"), box("mdat", []byte("x")), misplaced}, nil)
	var out bytes.Buffer
	if err := mp4.Faststart(bytes.NewReader(data), int64(len(data)), &out); err != nil {
		t.Fatal(err)
	}
	if out.Len() != len(data) {
		t.Fatalf("size changed from %d to %d", len(data), out.Len())
	}
}

func TestBoxesStopsAtTheLimitOfBoxes(t *testing.T) {
	data := bytes.Repeat(box("free"), 100_001)
	boxes, err := mp4.Boxes(bytes.NewReader(data), int64(len(data)))
	if !errors.Is(err, mp4.ErrMalformed) || len(boxes) != 100_000 {
		t.Fatalf("got %d boxes and %v", len(boxes), err)
	}
}

func TestBoxesReturnsTheBoxesBeforeABrokenOne(t *testing.T) {
	data, _ := file("stco")
	data = append(data, 1, 2, 3)
	boxes, err := mp4.Boxes(bytes.NewReader(data), int64(len(data)))
	if !errors.Is(err, mp4.ErrMalformed) || len(boxes) != 3 || mp4.IndexPosition(boxes) != mp4.End {
		t.Fatalf("got %+v and %v", boxes, err)
	}
}

func TestFaststartKeepsTrailingBytes(t *testing.T) {
	data, chunks := file("stco")
	data = append(data, 1, 2, 3)
	var out bytes.Buffer
	if err := mp4.Faststart(bytes.NewReader(data), int64(len(data)), &out); err != nil {
		t.Fatal(err)
	}
	result := out.Bytes()
	if len(result) != len(data) || !bytes.HasSuffix(result, []byte{1, 2, 3}) {
		t.Fatalf("trailing bytes lost: % x", result[len(result)-4:])
	}
	for i, o := range offsets(t, result, "stco") {
		if got := string(result[o : o+uint64(len(chunks[i]))]); got != string(chunks[i]) {
			t.Fatalf("chunk %d points at %q", i, got)
		}
	}
	broken := append(box("ftyp"), 1, 2, 3)
	if err := mp4.Faststart(bytes.NewReader(broken), int64(len(broken)), &bytes.Buffer{}); !errors.Is(err, mp4.ErrMalformed) {
		t.Fatalf("a file without index and broken boxes: %v", err)
	}
}

func FuzzFaststart(f *testing.F) {
	for _, kind := range []string{"stco", "co64"} {
		data, _ := file(kind)
		f.Add(data)
	}
	f.Add(bytes.Join([][]byte{box("ftyp"), box("mdat", []byte("x")), box("moov", box("trak", box("trak")))}, nil))
	f.Fuzz(func(t *testing.T, data []byte) {
		var out bytes.Buffer
		if err := mp4.Faststart(bytes.NewReader(data), int64(len(data)), &out); err == nil && out.Len() != len(data) {
			t.Fatalf("size changed from %d to %d", len(data), out.Len())
		}
	})
}
