package sponsor

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"sync"

	"golang.org/x/image/draw"
	"golang.org/x/image/webp"
)

// The limits of a file that is sent, and the side of the picture made of it.
const (
	MaxLogoBytes = 2 << 20
	maxLogoSide  = 2048
	minLogoSide  = 128
	maxLogoShape = 5 // times as wide as high, or as high as wide
	LogoSide     = 256
	logoMargin   = LogoSide / 9
)

// What is wrong with a file, as its sender reads it.
var (
	ErrLogoKind  = errors.New("send the logo as a PNG, JPEG or WebP file")
	ErrLogoBytes = errors.New("the file is over 2 MB: send a smaller one")
	ErrLogoBig   = errors.New("the picture is over 2048 pixels wide or high: send a smaller one")
	ErrLogoSmall = errors.New("the picture is too small: its longer side needs 128 pixels or more")
	ErrLogoShape = errors.New("the picture is too long and thin for a square sign: send the mark without the words")
	ErrLogoEmpty = errors.New("the picture is one plain color or empty: send the logo itself")
	ErrLogoRead  = errors.New("the file could not be read as a still picture: save it again as PNG and send that")
)

// decoding holds the memory of one picture at a time: the machine is small.
var decoding sync.Mutex

type format struct {
	config func([]byte) (image.Config, error)
	decode func([]byte) (image.Image, error)
}

// formatOf goes by the first bytes of a file, never by its name or by what the
// browser says of it.
func formatOf(b []byte) (format, bool) {
	r := func(b []byte) *bytes.Reader { return bytes.NewReader(b) }

	switch {
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return format{func(b []byte) (image.Config, error) { return png.DecodeConfig(r(b)) }, func(b []byte) (image.Image, error) { return png.Decode(r(b)) }}, true
	case bytes.HasPrefix(b, []byte("\xff\xd8\xff")):
		return format{func(b []byte) (image.Config, error) { return jpeg.DecodeConfig(r(b)) }, func(b []byte) (image.Image, error) { return jpeg.Decode(r(b)) }}, true
	case len(b) > 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return format{func(b []byte) (image.Config, error) { return webp.DecodeConfig(r(b)) }, func(b []byte) (image.Image, error) { return webp.Decode(r(b)) }}, true
	}

	return format{}, false
}

// Logo makes our own picture of a file that someone sent: a square PNG on a
// plain plate. Only its pixels are kept. What else a file may carry (a place, a
// name, a script) is gone, and the file itself is never stored or served.
func Logo(file []byte) ([]byte, error) {
	if len(file) > MaxLogoBytes {
		return nil, ErrLogoBytes
	}

	f, ok := formatOf(file)
	if !ok {
		return nil, ErrLogoKind
	}

	// The size is read before the pixels: a small file can hold a huge picture.
	c, err := f.config(file)

	switch {
	case err != nil:
		return nil, ErrLogoRead
	case c.Width > maxLogoSide || c.Height > maxLogoSide:
		return nil, ErrLogoBig
	case max(c.Width, c.Height) < minLogoSide:
		return nil, ErrLogoSmall
	}

	decoding.Lock()
	defer decoding.Unlock()

	src, err := f.decode(file)
	if err != nil || src.Bounds().Dx() != c.Width || src.Bounds().Dy() != c.Height {
		return nil, ErrLogoRead
	}

	out, err := plate(src)
	if err != nil {
		return nil, err
	}

	var b bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&b, out); err != nil {
		return nil, err
	}

	return b.Bytes(), nil
}

var (
	lightPlate = color.NRGBA{255, 255, 255, 255}
	darkPlate  = color.NRGBA{17, 23, 34, 255}
)

// plate puts a picture on its square.
func plate(src image.Image) (image.Image, error) {
	in, plain, clear := look(src)
	if plain {
		return nil, ErrLogoEmpty
	}

	w, h := in.Dx(), in.Dy()
	if max(w, h) > maxLogoShape*min(w, h) {
		return nil, ErrLogoShape
	}

	out := image.NewNRGBA(image.Rect(0, 0, LogoSide, LogoSide))
	to := out.Bounds()
	ground := lightPlate

	switch corner, same := corners(src, in); {
	case clear:
		if light(src, in) > 0.72 {
			ground = darkPlate
		}

		to = to.Inset(logoMargin)
	case abs(w-h)*20 <= max(w, h):
		// An opaque square is a finished sign already.
	case same:
		ground = corner
	}

	draw.Draw(out, out.Bounds(), image.NewUniform(ground), image.Point{}, draw.Src)
	draw.CatmullRom.Scale(out, inside(to, w, h), src, in, draw.Over, nil)

	return out, nil
}

func abs(n int) int { return max(n, -n) }

// inside is the largest place in r for a picture of w by h, in the middle.
func inside(r image.Rectangle, w, h int) image.Rectangle {
	side := max(w, h)
	x, y := max(1, r.Dx()*w/side), max(1, r.Dy()*h/side)
	at := r.Min.Add(image.Pt((r.Dx()-x)/2, (r.Dy()-y)/2))

	return image.Rectangle{Min: at, Max: at.Add(image.Pt(x, y))}
}

// look finds the part of a picture that shows, whether that is one plain
// color, and whether something shows through it.
func look(src image.Image) (in image.Rectangle, plain, clear bool) {
	b := src.Bounds()
	in = image.Rectangle{Min: b.Max, Max: b.Min}
	plain = true

	var first color.NRGBA

	seen := false

	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := color.NRGBAModel.Convert(src.At(x, y)).(color.NRGBA)
			if c.A < 250 {
				clear = true
			}

			if c.A < 16 {
				continue
			}

			in.Min.X, in.Min.Y = min(in.Min.X, x), min(in.Min.Y, y)
			in.Max.X, in.Max.Y = max(in.Max.X, x+1), max(in.Max.Y, y+1)

			if !seen {
				first, seen = c, true
			}

			plain = plain && near(c, first)
		}
	}

	// One color is a logo where the picture has a shape: a white mark on
	// nothing. It is none where it fills its whole box.
	if seen && plain && clear {
		plain = filled(src, in)
	}

	return in, plain, clear
}

func filled(src image.Image, in image.Rectangle) bool {
	for y := in.Min.Y; y < in.Max.Y; y++ {
		for x := in.Min.X; x < in.Max.X; x++ {
			if _, _, _, a := src.At(x, y).RGBA(); a < 0x8000 {
				return false
			}
		}
	}

	return true
}

func near(a, b color.NRGBA) bool {
	d := func(a, b uint8) int { return abs(int(a) - int(b)) }

	return max(d(a.R, b.R), d(a.G, b.G), d(a.B, b.B)) <= 10
}

// corners is the color in the corners of a picture, when they are alike.
func corners(src image.Image, in image.Rectangle) (color.NRGBA, bool) {
	at := func(x, y int) color.NRGBA { return color.NRGBAModel.Convert(src.At(x, y)).(color.NRGBA) }
	c := at(in.Min.X, in.Min.Y)
	c.A = 255

	return c, near(c, at(in.Max.X-1, in.Min.Y)) && near(c, at(in.Min.X, in.Max.Y-1)) && near(c, at(in.Max.X-1, in.Max.Y-1))
}

// light is how light a picture is where it shows, 0 to 1.
func light(src image.Image, in image.Rectangle) float64 {
	var sum, weight float64

	for y := in.Min.Y; y < in.Max.Y; y++ {
		for x := in.Min.X; x < in.Max.X; x++ {
			c := color.NRGBAModel.Convert(src.At(x, y)).(color.NRGBA)
			a := float64(c.A)
			sum += a * (0.2126*float64(c.R) + 0.7152*float64(c.G) + 0.0722*float64(c.B)) / 255
			weight += a
		}
	}

	if weight == 0 {
		return 0
	}

	return sum / weight
}
