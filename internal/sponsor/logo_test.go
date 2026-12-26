package sponsor

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"strings"
	"testing"
)

func picture(w, h int, at func(x, y int) color.NRGBA) image.Image {
	p := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			p.SetNRGBA(x, y, at(x, y))
		}
	}

	return p
}

func asPNG(t *testing.T, p image.Image) []byte {
	t.Helper()

	var b bytes.Buffer
	if err := png.Encode(&b, p); err != nil {
		t.Fatal(err)
	}

	return b.Bytes()
}

var (
	red   = color.NRGBA{200, 20, 30, 255}
	white = color.NRGBA{255, 255, 255, 255}
	none  = color.NRGBA{}
)

// disc is a mark on a ground.
func disc(w, h int, mark, ground color.NRGBA) image.Image {
	return picture(w, h, func(x, y int) color.NRGBA {
		dx, dy := float64(2*x-w)/float64(w), float64(2*y-h)/float64(h)
		if dx*dx+dy*dy < 0.6 {
			return mark
		}

		return ground
	})
}

func TestALogoIsMadeAnew(t *testing.T) {
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, disc(400, 300, red, white), nil); err != nil {
		t.Fatal(err)
	}

	hidden := asPNG(t, disc(300, 300, red, white))
	text := []byte("Comment\x00<script>alert(1)</script>")
	chunk := binary.BigEndian.AppendUint32(nil, uint32(len(text)))
	chunk = append(append(chunk, "tEXt"...), text...)
	chunk = binary.BigEndian.AppendUint32(chunk, crc32.ChecksumIEEE(chunk[4:]))
	hidden = append(append(append([]byte{}, hidden[:33]...), chunk...), hidden[33:]...)
	hidden = append(hidden, "<?php evil() ?>"...)

	webp, err := os.ReadFile("../../web/static/logos/openai.webp")
	if err != nil {
		t.Fatal(err)
	}

	for name, c := range map[string]struct {
		file           []byte
		corner, middle color.NRGBA
	}{
		"a mark on nothing":           {asPNG(t, disc(500, 500, red, none)), lightPlate, red},
		"a white mark on nothing":     {asPNG(t, disc(500, 500, white, none)), darkPlate, white},
		"an opaque square":            {asPNG(t, disc(300, 300, white, red)), red, white},
		"a wide one on its own color": {asPNG(t, disc(900, 300, white, red)), red, white},
		"a JPEG":                      {jpg.Bytes(), white, red},
		"one with something in it":    {hidden, white, red},
		"a WebP":                      {webp, color.NRGBA{}, color.NRGBA{}},
	} {
		out, err := Logo(c.file)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}

		p, err := png.Decode(bytes.NewReader(out))
		if err != nil || p.Bounds() != image.Rect(0, 0, LogoSide, LogoSide) {
			t.Errorf("%s: %v, %v", name, p, err)
			continue
		}

		if bytes.Contains(out, []byte("script")) || bytes.Contains(out, []byte("php")) || bytes.Contains(out, []byte("tEXt")) {
			t.Errorf("%s: what was hidden in the file is still there", name)
		}

		get := func(x, y int) color.NRGBA { return color.NRGBAModel.Convert(p.At(x, y)).(color.NRGBA) }
		if c.middle.A > 0 && (!near(get(2, 2), c.corner) || !near(get(128, 128), c.middle)) {
			t.Errorf("%s: corner %v, middle %v", name, get(2, 2), get(128, 128))
		}
	}
}

func TestWhatIsNoLogoIsRefused(t *testing.T) {
	var anim bytes.Buffer
	if err := gif.Encode(&anim, disc(200, 200, red, white), nil); err != nil {
		t.Fatal(err)
	}

	// A few bytes that say they are 60,000 pixels wide.
	bomb := asPNG(t, disc(200, 200, red, white))
	binary.BigEndian.PutUint32(bomb[16:], 60000)
	binary.BigEndian.PutUint32(bomb[29:], crc32.ChecksumIEEE(bomb[12:29]))

	half := asPNG(t, disc(300, 300, red, white))

	for name, c := range map[string]struct {
		file []byte
		want error
	}{
		"an SVG":            {[]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), ErrLogoKind},
		"a GIF":             {anim.Bytes(), ErrLogoKind},
		"a page":            {[]byte("<html></html>"), ErrLogoKind},
		"nothing":           {nil, ErrLogoKind},
		"a heavy file":      {[]byte("\x89PNG\r\n\x1a\n" + strings.Repeat("x", MaxLogoBytes)), ErrLogoBytes},
		"a huge picture":    {bomb, ErrLogoBig},
		"a small one":       {asPNG(t, disc(100, 60, red, white)), ErrLogoSmall},
		"a thin one":        {asPNG(t, disc(1200, 100, red, white)), ErrLogoShape},
		"a plain color":     {asPNG(t, picture(200, 200, func(int, int) color.NRGBA { return red })), ErrLogoEmpty},
		"nothing to see":    {asPNG(t, picture(200, 200, func(int, int) color.NRGBA { return none })), ErrLogoEmpty},
		"a half of a file":  {half[:len(half)/2], ErrLogoRead},
		"only a PNG's name": {[]byte("\x89PNG\r\n\x1a\nhello"), ErrLogoRead},
		"a broken WebP":     {[]byte("RIFF\x00\x00\x00\x00WEBPVP8 junkjunkjunk"), ErrLogoRead},
	} {
		if _, err := Logo(c.file); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}

func FuzzLogo(f *testing.F) {
	f.Add([]byte("\x89PNG\r\n\x1a\n"))
	f.Add([]byte("\xff\xd8\xff"))
	f.Add([]byte("RIFF\x00\x00\x00\x00WEBPVP8 "))
	f.Fuzz(func(t *testing.T, b []byte) {
		if out, err := Logo(b); (out == nil) == (err == nil) {
			t.Errorf("%d bytes and %v", len(out), err)
		}
	})
}
