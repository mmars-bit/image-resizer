package image

import (
	"fmt"
	"math"

	"github.com/davidbyttow/govips/v2/vips"
)

const previewMaxEdge = 2048

type Processor struct {
	limits Limits
}

func NewProcessor(limits Limits) *Processor {
	return &Processor{limits: limits}
}

func (p *Processor) Process(input []byte, req Request) (Result, error) {
	if err := p.validate(req); err != nil {
		return Result{}, err
	}

	img, err := p.load(input)
	if err != nil {
		return Result{}, err
	}
	defer img.Close()
	inputWidth, inputHeight := img.Width(), img.Height()

	switch req.Mode {
	case ModeConvert:
		req.Width, req.Height = inputWidth, inputHeight
		if !p.validDimensions(req.Width, req.Height) {
			return Result{}, ErrInvalidDimensions
		}
	case ModeStretch:
		if req.ManualCrop {
			err = manualCropAndResize(img, req)
		} else {
			err = img.ResizeWithVScale(float64(req.Width)/float64(inputWidth), float64(req.Height)/float64(inputHeight), vips.KernelLanczos3)
		}
	case ModeCrop:
		err = crop(img, req)
	}
	if err != nil {
		return Result{}, fmt.Errorf("transform image: %w", err)
	}
	if img.Width() != req.Width || img.Height() != req.Height {
		return Result{}, fmt.Errorf("transform image: unexpected output size %dx%d", img.Width(), img.Height())
	}

	// Stripping drops the ICC profile and GIF cannot store one, so bake it into sRGB.
	if req.StripMetadata || req.Format == FormatGIF {
		_ = img.OptimizeICCProfile()
	}
	if req.StripMetadata {
		if err := img.RemoveMetadata(); err != nil {
			return Result{}, fmt.Errorf("remove metadata: %w", err)
		}
	}
	data, contentType, extension, err := export(img, req)
	if err != nil {
		return Result{}, fmt.Errorf("export image: %w", err)
	}
	return Result{
		Data: data, ContentType: contentType, Extension: extension,
		Width: img.Width(), Height: img.Height(), InputWidth: inputWidth, InputHeight: inputHeight,
	}, nil
}

// Preview renders a browser-friendly version of images the browser cannot decode itself.
func (p *Processor) Preview(input []byte) (Result, error) {
	img, err := p.load(input)
	if err != nil {
		return Result{}, err
	}
	defer img.Close()
	inputWidth, inputHeight := img.Width(), img.Height()

	if err := img.ThumbnailWithSize(previewMaxEdge, previewMaxEdge, vips.InterestingNone, vips.SizeDown); err != nil {
		return Result{}, fmt.Errorf("scale preview: %w", err)
	}
	_ = img.OptimizeICCProfile()
	data, contentType, extension, err := export(img, Request{Format: FormatWebP, Quality: 80, StripMetadata: true})
	if err != nil {
		return Result{}, fmt.Errorf("export preview: %w", err)
	}
	return Result{
		Data: data, ContentType: contentType, Extension: extension,
		Width: img.Width(), Height: img.Height(), InputWidth: inputWidth, InputHeight: inputHeight,
	}, nil
}

func (p *Processor) load(input []byte) (*vips.ImageRef, error) {
	img, err := vips.NewImageFromBuffer(input)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupportedImage, err)
	}
	if err := p.prepare(img); err != nil {
		img.Close()
		return nil, err
	}
	return img, nil
}

func (p *Processor) prepare(img *vips.ImageRef) error {
	if err := img.AutoRotate(); err != nil {
		return fmt.Errorf("autorotate image: %w", err)
	}
	if img.Width() <= 0 || img.Height() <= 0 {
		return ErrUnsupportedImage
	}
	if int64(img.Width())*int64(img.Height()) > int64(p.limits.MaxMegapixels)*1_000_000 {
		return ErrTooManyPixels
	}
	return nil
}

func (p *Processor) validDimensions(width, height int) bool {
	return width > 0 && height > 0 && width <= p.limits.MaxWidth && height <= p.limits.MaxHeight
}

func (p *Processor) validate(req Request) error {
	if req.Mode != ModeStretch && req.Mode != ModeCrop && req.Mode != ModeConvert {
		return ErrInvalidMode
	}
	if req.Mode != ModeConvert && !p.validDimensions(req.Width, req.Height) {
		return ErrInvalidDimensions
	}
	if req.Format != FormatJPEG && req.Format != FormatPNG && req.Format != FormatWebP && req.Format != FormatAVIF && req.Format != FormatGIF {
		return ErrInvalidFormat
	}
	if req.Quality < 1 || req.Quality > 100 {
		return ErrInvalidQuality
	}
	if req.Mode == ModeCrop && !validCrop(req.CropX, true) {
		return ErrInvalidCrop
	}
	if req.Mode == ModeCrop && !validCrop(req.CropY, false) {
		return ErrInvalidCrop
	}
	if req.ManualCrop && !validManualCrop(req) {
		return ErrInvalidManualCrop
	}
	return nil
}

func validManualCrop(req Request) bool {
	values := []float64{req.CropLeft, req.CropTop, req.CropWidth, req.CropHeight}
	for _, value := range values {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return false
		}
	}
	return (req.Mode == ModeCrop || req.Mode == ModeStretch) && req.CropLeft >= 0 && req.CropTop >= 0 && req.CropLeft < 1 && req.CropTop < 1 && req.CropWidth > 0 && req.CropHeight > 0 && req.CropWidth <= 1 && req.CropHeight <= 1 && req.CropLeft+req.CropWidth <= 1 && req.CropTop+req.CropHeight <= 1
}

func crop(img *vips.ImageRef, req Request) error {
	if req.ManualCrop {
		left, top, width, height := manualCropArea(img, req)
		if err := img.ExtractArea(left, top, width, height); err != nil {
			return err
		}
	}
	return resizeAndCrop(img, req)
}

func resizeAndCrop(img *vips.ImageRef, req Request) error {
	scale := math.Max(float64(req.Width)/float64(img.Width()), float64(req.Height)/float64(img.Height()))
	if err := img.Resize(scale, vips.KernelLanczos3); err != nil {
		return err
	}
	left := positionedOffset(img.Width()-req.Width, req.CropX)
	top := positionedOffset(img.Height()-req.Height, req.CropY)
	return img.ExtractArea(left, top, req.Width, req.Height)
}

func manualCropAndResize(img *vips.ImageRef, req Request) error {
	left, top, width, height := manualCropArea(img, req)
	if err := img.ExtractArea(left, top, width, height); err != nil {
		return err
	}
	return img.ResizeWithVScale(float64(req.Width)/float64(width), float64(req.Height)/float64(height), vips.KernelLanczos3)
}

func manualCropArea(img *vips.ImageRef, req Request) (int, int, int, int) {
	left := int(math.Floor(req.CropLeft * float64(img.Width())))
	top := int(math.Floor(req.CropTop * float64(img.Height())))
	right := min(img.Width(), max(left+1, int(math.Ceil((req.CropLeft+req.CropWidth)*float64(img.Width())))))
	bottom := min(img.Height(), max(top+1, int(math.Ceil((req.CropTop+req.CropHeight)*float64(img.Height())))))
	return left, top, right - left, bottom - top
}

func positionedOffset(remaining int, position string) int {
	if remaining <= 0 {
		return 0
	}
	switch position {
	case "right", "bottom":
		return remaining
	case "center":
		return remaining / 2
	default:
		return 0
	}
}

func validCrop(value string, horizontal bool) bool {
	if horizontal {
		return value == "left" || value == "center" || value == "right"
	}
	return value == "top" || value == "center" || value == "bottom"
}

func export(img *vips.ImageRef, req Request) ([]byte, string, string, error) {
	switch req.Format {
	case FormatJPEG:
		if img.HasAlpha() {
			if err := img.Flatten(&vips.Color{R: 0, G: 0, B: 0}); err != nil {
				return nil, "", "", err
			}
		}
		data, _, err := img.ExportJpeg(&vips.JpegExportParams{Quality: req.Quality, StripMetadata: req.StripMetadata, OptimizeCoding: true})
		return data, "image/jpeg", "jpg", err
	case FormatPNG:
		data, _, err := img.ExportPng(&vips.PngExportParams{Compression: 6, StripMetadata: req.StripMetadata})
		return data, "image/png", "png", err
	case FormatWebP:
		data, _, err := img.ExportWebp(&vips.WebpExportParams{Quality: req.Quality, StripMetadata: req.StripMetadata, ReductionEffort: 4})
		return data, "image/webp", "webp", err
	case FormatAVIF:
		data, _, err := img.ExportAvif(&vips.AvifExportParams{Quality: req.Quality, StripMetadata: req.StripMetadata, Effort: 4})
		return data, "image/avif", "avif", err
	case FormatGIF:
		data, _, err := img.ExportGIF(vips.NewGifExportParams())
		return data, "image/gif", "gif", err
	default:
		return nil, "", "", ErrInvalidFormat
	}
}
