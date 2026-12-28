// Package report holds the info document of lean-media: everything known
// about one medium, as returned by "lean-media info" and GET /media/{sha256}.
package report

// Kinds of media.
const (
	KindPhoto     = "photo"
	KindGraphic   = "graphic"
	KindAnimation = "animation"
	KindVector    = "vector"
	KindVideo     = "video"
	KindAudio     = "audio"
)

// Document is the info document of one medium.
type Document struct {
	SHA256   string   `json:"sha256"`
	File     File     `json:"file"`
	Results  []Result `json:"results"`
	Analysis Analysis `json:"analysis"`
}

// File describes the input file.
type File struct {
	Name  string `json:"name"`
	MIME  string `json:"mime"`
	Bytes int64  `json:"bytes"`
}

// Analysis holds the properties of a medium. Image fields are empty for
// video and audio, and the other way round.
type Analysis struct {
	Transparency *bool     `json:"transparency,omitempty"`
	Metadata     *Metadata `json:"metadata,omitempty"`
	Animated     *bool     `json:"animated,omitempty"`
	Kind         string    `json:"kind"`
	Format       string    `json:"format"`
	ColorSpace   string    `json:"colorSpace,omitempty"`
	ICCProfile   string    `json:"iccProfile,omitempty"`
	Colors       string    `json:"colors,omitempty"`
	ViewBox      string    `json:"viewBox,omitempty"`
	Container    string    `json:"container,omitempty"`
	Index        string    `json:"index,omitempty"`
	Streams      []Stream  `json:"streams,omitempty"`
	Width        int       `json:"width,omitempty"`
	Height       int       `json:"height,omitempty"`
	Frames       int       `json:"frames,omitempty"`
	BitDepth     int       `json:"bitDepth,omitempty"`
	Duration     float64   `json:"duration,omitempty"`
	BitRate      int64     `json:"bitRate,omitempty"`
}

// Metadata tells which metadata the input carries.
type Metadata struct {
	EXIF        bool `json:"exif"`
	XMP         bool `json:"xmp"`
	GPS         bool `json:"gps"`
	Orientation int  `json:"orientation,omitempty"`
}

// Stream is one stream of a video or audio file.
type Stream struct {
	Type       string  `json:"type"`
	Codec      string  `json:"codec"`
	Width      int     `json:"width,omitempty"`
	Height     int     `json:"height,omitempty"`
	FrameRate  float64 `json:"frameRate,omitempty"`
	SampleRate int     `json:"sampleRate,omitempty"`
	Channels   int     `json:"channels,omitempty"`
}

// Result is the outcome of one recipe.
type Result struct {
	Preview    *Preview    `json:"preview,omitempty"`
	Faststart  *Encoding   `json:"faststart,omitempty"`
	Vector     *Encoding   `json:"vector,omitempty"`
	Video      *Video      `json:"video,omitempty"`
	Recipe     string      `json:"recipe"`
	Created    string      `json:"created"`
	Target     *Target     `json:"target,omitempty"`
	Renditions []Rendition `json:"renditions,omitempty"`
	Errors     []Failure   `json:"errors"`
}

// Target is the quality every variant reaches.
type Target struct {
	Measure string `json:"measure"`
	Source  string `json:"source"`
	// Score is the fixed target; with a reference target each rendition holds its own.
	Score float64 `json:"score,omitempty"`
}

// Rendition is one crop at one width.
type Rendition struct {
	Crop     string     `json:"crop"`
	Variants []Encoding `json:"variants"`
	Rejected []Rejected `json:"rejected"`
	Fallback Encoding   `json:"fallback"`
	Width    int        `json:"width"`
	Height   int        `json:"height"`
	// Target is the score of the JPEG reference of this rendition, when the
	// target comes from the reference.
	Target float64 `json:"target,omitempty"`
}

// Video is an animated GIF as silent video, the smallest file first.
type Video struct {
	Variants []Encoding `json:"variants"`
	Rejected []Rejected `json:"rejected"`
	Width    int        `json:"width"`
	Height   int        `json:"height"`
}

// Encoding is a produced file.
type Encoding struct {
	File    string  `json:"file"`
	Format  string  `json:"format"`
	Tool    string  `json:"tool"`
	Setting string  `json:"setting,omitempty"`
	Bytes   int64   `json:"bytes"`
	Score   float64 `json:"score,omitempty"`
}

// Rejected is a candidate that did not win.
type Rejected struct {
	Format string  `json:"format"`
	Reason string  `json:"reason"`
	Bytes  int64   `json:"bytes,omitempty"`
	Score  float64 `json:"score,omitempty"`
}

// Preview is the placeholder graphic of an image.
type Preview struct {
	File   string `json:"file"`
	Bytes  int64  `json:"bytes"`
	Shapes int    `json:"shapes"`
}

// Failure is a failed tool call.
type Failure struct {
	Tool    string `json:"tool"`
	Message string `json:"message"`
	Code    int    `json:"code"`
}
