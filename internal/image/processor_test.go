package image

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"testing"

	"github.com/davidbyttow/govips/v2/vips"
)

var testProcessor = NewProcessor(Limits{MaxWidth: 16_384, MaxHeight: 16_384, MaxMegapixels: 100})

func TestMain(m *testing.M) {
	if err := vips.Startup(nil); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	vips.Shutdown()
	os.Exit(code)
}

func TestStretchProducesExactDimensions(t *testing.T) {
	result := processFixture(t, 400, 300, Request{Width: 1920, Height: 1080, Mode: ModeStretch, Format: FormatPNG, Quality: 85, StripMetadata: true})
	assertDimensions(t, result.Data, 1920, 1080)
}

func TestCropProducesExactDimensionsAndPreservesAspectBeforeCrop(t *testing.T) {
	left := processFixture(t, 400, 300, Request{Width: 100, Height: 300, Mode: ModeCrop, Format: FormatPNG, Quality: 85, CropX: "left", CropY: "center", StripMetadata: true})
	right := processFixture(t, 400, 300, Request{Width: 100, Height: 300, Mode: ModeCrop, Format: FormatPNG, Quality: 85, CropX: "right", CropY: "center", StripMetadata: true})
	assertDimensions(t, left.Data, 100, 300)
	assertDimensions(t, right.Data, 100, 300)

	leftImage := decodePNG(t, left.Data)
	rightImage := decodePNG(t, right.Data)
	leftRed, _, _, _ := leftImage.At(0, 150).RGBA()
	rightRed, _, _, _ := rightImage.At(0, 150).RGBA()
	// Cover must crop the original 4:3 raster, not stretch it to 1:3.
	if leftRed > 2<<8 || rightRed < 40<<8 {
		t.Fatalf("crop positions indicate a stretched source: left=%d right=%d", leftRed>>8, rightRed>>8)
	}
}

func TestManualCropProducesTargetDimensionsAndUsesSelectedArea(t *testing.T) {
	result := processFixture(t, 400, 300, Request{
		Width: 1920, Height: 1080, Mode: ModeCrop, Format: FormatPNG, Quality: 85,
		CropX: "center", CropY: "center", ManualCrop: true, CropLeft: 0.75, CropTop: 0, CropWidth: 0.25, CropHeight: 1,
		StripMetadata: true,
	})
	assertDimensions(t, result.Data, 1920, 1080)
	img := decodePNG(t, result.Data)
	red, _, _, _ := img.At(0, 540).RGBA()
	if red < 40<<8 {
		t.Fatalf("manual crop did not use the selected right-hand image area: red=%d", red>>8)
	}
	_, green, _, _ := img.At(960, 10).RGBA()
	if green < 100<<8 {
		t.Fatalf("manual crop stretched instead of covering the target ratio: green=%d", green>>8)
	}
}

func TestStretchCropsThenProducesTargetDimensions(t *testing.T) {
	result := processFixture(t, 400, 300, Request{
		Width: 1920, Height: 1080, Mode: ModeStretch, Format: FormatPNG, Quality: 85,
		ManualCrop: true, CropLeft: 0.75, CropTop: 0, CropWidth: 0.25, CropHeight: 1, StripMetadata: true,
	})
	assertDimensions(t, result.Data, 1920, 1080)
	img := decodePNG(t, result.Data)
	red, _, _, _ := img.At(0, 540).RGBA()
	if red < 40<<8 {
		t.Fatalf("stretch did not use the selected crop area: red=%d", red>>8)
	}
}

func TestConvertKeepsOriginalDimensions(t *testing.T) {
	for format, want := range map[string]vips.ImageType{
		FormatJPEG: vips.ImageTypeJPEG,
		FormatPNG:  vips.ImageTypePNG,
		FormatWebP: vips.ImageTypeWEBP,
		FormatAVIF: vips.ImageTypeAVIF,
		FormatGIF:  vips.ImageTypeGIF,
	} {
		t.Run(format, func(t *testing.T) {
			result := processFixture(t, 400, 300, Request{Mode: ModeConvert, Format: format, Quality: 85, StripMetadata: true})
			assertDimensions(t, result.Data, 400, 300)
			if got := vips.DetermineImageType(result.Data); got != want {
				t.Fatalf("image type = %v, want %v", got, want)
			}
		})
	}
}

func TestConvertHEICToPNG(t *testing.T) {
	img := fixtureImage(t, 400, 300)
	defer img.Close()
	heic, _, err := img.ExportHeif(vips.NewHeifExportParams())
	if err != nil {
		t.Fatal(err)
	}
	if got := vips.DetermineImageType(heic); got != vips.ImageTypeHEIF {
		t.Fatalf("fixture type = %v, want HEIF", got)
	}
	result, err := testProcessor.Process(heic, Request{Mode: ModeConvert, Format: FormatPNG, Quality: 85, StripMetadata: true})
	if err != nil {
		t.Fatal(err)
	}
	if size := decodePNG(t, result.Data).Bounds().Size(); size != image.Pt(400, 300) {
		t.Fatalf("size = %v, want 400x300", size)
	}
}

func TestStrippingWideGamutProfileKeepsColors(t *testing.T) {
	img := fixtureImage(t, 200, 200)
	defer img.Close()
	if err := img.TransformICCProfile("p3"); err != nil {
		t.Fatal(err)
	}
	data, _, err := img.ExportPng(vips.NewPngExportParams())
	if err != nil {
		t.Fatal(err)
	}
	wideRed, _, _, _ := decodePNG(t, data).At(190, 20).RGBA()
	if wideRed>>8 > 185 {
		t.Fatalf("fixture was not converted to P3: red=%d", wideRed>>8)
	}
	result, err := testProcessor.Process(data, Request{Mode: ModeConvert, Format: FormatPNG, Quality: 85, StripMetadata: true})
	if err != nil {
		t.Fatal(err)
	}
	red, _, _, _ := decodePNG(t, result.Data).At(190, 20).RGBA()
	if math.Abs(float64(red>>8)-190) > 4 {
		t.Fatalf("red = %d, want about 190", red>>8)
	}
}

func TestConvertRespectsDimensionLimits(t *testing.T) {
	img := fixtureImage(t, 400, 300)
	defer img.Close()
	data, _, err := img.ExportPng(vips.NewPngExportParams())
	if err != nil {
		t.Fatal(err)
	}
	processor := NewProcessor(Limits{MaxWidth: 399, MaxHeight: 399, MaxMegapixels: 100})
	_, err = processor.Process(data, Request{Mode: ModeConvert, Format: FormatPNG, Quality: 85})
	if !errors.Is(err, ErrInvalidDimensions) {
		t.Fatalf("error = %v, want %v", err, ErrInvalidDimensions)
	}
}

func TestPreviewScalesDownAndReportsOriginalDimensions(t *testing.T) {
	img := fixtureImage(t, 4096, 1024)
	defer img.Close()
	data, _, err := img.ExportPng(vips.NewPngExportParams())
	if err != nil {
		t.Fatal(err)
	}
	result, err := testProcessor.Preview(data)
	if err != nil {
		t.Fatal(err)
	}
	assertDimensions(t, result.Data, 2048, 512)
	if result.InputWidth != 4096 || result.InputHeight != 1024 {
		t.Fatalf("input = %dx%d, want 4096x1024", result.InputWidth, result.InputHeight)
	}
}

func TestInvalidRequestsAreRejected(t *testing.T) {
	base := Request{Width: 100, Height: 100, Mode: ModeStretch, Format: FormatPNG, Quality: 85}
	for name, mutate := range map[string]func(*Request){
		"dimensions": func(r *Request) { r.Width = 0 },
		"mode":       func(r *Request) { r.Mode = "unknown" },
		"quality":    func(r *Request) { r.Quality = 101 },
		"manual crop": func(r *Request) {
			r.Mode = ModeCrop
			r.CropX, r.CropY = "center", "center"
			r.ManualCrop, r.CropLeft, r.CropWidth = true, 0.9, 0.2
		},
		"non-finite crop": func(r *Request) {
			r.Mode = ModeCrop
			r.CropX, r.CropY = "center", "center"
			r.ManualCrop, r.CropLeft, r.CropWidth, r.CropHeight = true, math.NaN(), 1, 1
		},
	} {
		t.Run(name, func(t *testing.T) {
			req := base
			mutate(&req)
			if err := testProcessor.validate(req); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func fixtureImage(t *testing.T, width, height int) *vips.ImageRef {
	t.Helper()
	fixture := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			fixture.SetNRGBA(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: 120, A: 255})
		}
	}
	img, err := vips.NewImageFromGoImage(fixture)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func processFixture(t *testing.T, width, height int, req Request) Result {
	t.Helper()
	img := fixtureImage(t, width, height)
	data, _, err := img.ExportPng(vips.NewPngExportParams())
	img.Close()
	if err != nil {
		t.Fatal(err)
	}
	result, err := testProcessor.Process(data, req)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func assertDimensions(t *testing.T, data []byte, width, height int) {
	t.Helper()
	img, err := vips.NewImageFromBuffer(data)
	if err != nil {
		t.Fatal(err)
	}
	defer img.Close()
	if img.Width() != width || img.Height() != height {
		t.Fatalf("got %dx%d, want %dx%d", img.Width(), img.Height(), width, height)
	}
}

func decodePNG(t *testing.T, data []byte) image.Image {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return img
}
