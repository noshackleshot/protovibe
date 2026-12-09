package server

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/http"
)

// iconColor — нейтральная заливка для иконок PWA-манифеста: без текста, без
// привязки к theme_color конкретного прототипа (иконка общая на всех /static/).
var iconColor = color.RGBA{R: 0x18, G: 0x18, B: 0x1b, A: 0xff}

func solidPNG(size int, c color.RGBA) ([]byte, error) {
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (a *App) handleIcon(data []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		w.Write(data)
	}
}
