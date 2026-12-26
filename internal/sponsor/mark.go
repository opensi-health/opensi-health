package sponsor

import (
	"image"
	"math"

	"golang.org/x/image/draw"
)

// Whether a logo is a copy of one that stands on this site for a service we
// track. A sign must not be taken for one of those.

// markSide is the side of the small picture two logos are compared by.
const markSide = 24

// Mark is the shape of a logo, small enough to compare with all
// others. The ground it stands on is not part of it.
type Mark struct {
	light [markSide * markSide]float32 // brightness, its mean 0 and its length 1
	wide  float64                      // width by height
}

// Marks reads a picture in two ways: what stands on its ground, and the picture
// as it is, for an app's icon that somebody put on a ground of their own.
func Marks(src image.Image) []Mark {
	var out []Mark

	for _, whole := range []bool{false, true} {
		if m, ok := markOf(src, whole); ok {
			out = append(out, m)
		}
	}

	return out
}

// markOf is false for a picture with nothing on it.
func markOf(src image.Image, whole bool) (m Mark, ok bool) {
	b := src.Bounds()
	at := func(x, y int) [3]float64 {
		r, g, bl, _ := src.At(x, y).RGBA()

		return [3]float64{float64(r) / 65535, float64(g) / 65535, float64(bl) / 65535}
	}

	ground := at(b.Min.X, b.Min.Y)
	in := image.Rectangle{Min: b.Max, Max: b.Min}
	n := 0

	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := at(x, y)
			if !whole && apart(c, ground) < 0.12 {
				continue
			}

			in = in.Union(image.Rect(x, y, x+1, y+1))
			n++
		}
	}

	if n < 16 || in.Dx() < 4 || in.Dy() < 4 {
		return m, false
	}

	m.wide = float64(in.Dx()) / float64(in.Dy())

	small := image.NewNRGBA(image.Rect(0, 0, markSide, markSide))
	draw.BiLinear.Scale(small, small.Bounds(), src, in, draw.Src, nil)

	var light [markSide * markSide]float64

	mean, length := 0.0, 0.0

	for i := range light {
		p := small.Pix[4*i:]
		light[i] = 0.3*float64(p[0]) + 0.59*float64(p[1]) + 0.11*float64(p[2])
		mean += light[i] / float64(len(light))
	}

	for _, v := range light {
		length += (v - mean) * (v - mean)
	}

	if length = math.Sqrt(length); length < 1 {
		return m, false
	}

	for i, v := range light {
		m.light[i] = float32((v - mean) / length)
	}

	return m, true
}

func apart(a, b [3]float64) float64 {
	return math.Sqrt((a[0]-b[0])*(a[0]-b[0]) + (a[1]-b[1])*(a[1]-b[1]) + (a[2]-b[2])*(a[2]-b[2]))
}

// alike reports how alike two marks are in shape, from 0 to 1. The same shape
// light on dark and dark on light is the same.
func (m Mark) alike(o Mark) float64 {
	if r := m.wide / o.wide; r < 0.8 || r > 1.25 {
		return 0
	}

	sum := 0.0
	for i := range m.light {
		sum += float64(m.light[i]) * float64(o.light[i])
	}

	return math.Abs(sum)
}

// sameMark is how alike two logos are when one is a copy of the other.
const sameMark = 0.95

// Copied reports whether one of these marks is one of those.
func Copied(these, those []Mark) bool {
	for _, a := range these {
		for _, b := range those {
			if a.alike(b) >= sameMark {
				return true
			}
		}
	}

	return false
}

// LogoMarks reads the marks of a logo that Logo made, or of one of ours.
func LogoMarks(file []byte) []Mark {
	f, ok := formatOf(file)
	if !ok {
		return nil
	}

	img, err := f.decode(file)
	if err != nil {
		return nil
	}

	return Marks(img)
}
