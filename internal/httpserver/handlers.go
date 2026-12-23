package httpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"image-resizer/internal/image"
)

func (s *Server) resize(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	data, uploadName, ok := s.readUpload(w, r)
	if !ok {
		return
	}
	req, err := parseRequest(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, requestErrorMessage(err))
		return
	}
	s.logger.Info("resize request", "bytes", len(data), "width", req.Width, "height", req.Height, "mode", req.Mode, "format", req.Format)

	if !s.acquire(r) {
		return
	}
	defer s.release()
	result, err := s.processor.Process(data, req)
	if err != nil {
		s.writeProcessError(w, err, started)
		return
	}

	filename := outputFilename(uploadName, req.Mode, result)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	writeImage(w, result, result.Width, result.Height)
	s.logger.Info("image resized", "duration", time.Since(started), "input_width", result.InputWidth, "input_height", result.InputHeight, "output_width", result.Width, "output_height", result.Height, "format", req.Format)
}

// preview reports the original dimensions because the rendered image may be scaled down.
func (s *Server) preview(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	data, _, ok := s.readUpload(w, r)
	if !ok {
		return
	}
	if !s.acquire(r) {
		return
	}
	defer s.release()
	result, err := s.processor.Preview(data)
	if err != nil {
		s.writeProcessError(w, err, started)
		return
	}
	writeImage(w, result, result.InputWidth, result.InputHeight)
	s.logger.Info("preview created", "duration", time.Since(started), "input_width", result.InputWidth, "input_height", result.InputHeight)
}

func (s *Server) readUpload(w http.ResponseWriter, r *http.Request) ([]byte, string, bool) {
	// The extra space admits multipart boundaries and the small form fields.
	r.Body = http.MaxBytesReader(w, r.Body, s.config.MaxUploadBytes+(1<<20))
	if err := r.ParseMultipartForm(s.config.MaxUploadBytes + (1 << 20)); err != nil {
		s.handleMultipartError(w, err)
		return nil, "", false
	}
	defer r.MultipartForm.RemoveAll()

	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "Bitte wählen Sie eine Bilddatei aus.")
		return nil, "", false
	}
	defer file.Close()
	if header.Size <= 0 {
		writeError(w, http.StatusBadRequest, "Die hochgeladene Datei ist leer.")
		return nil, "", false
	}
	if header.Size > s.config.MaxUploadBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "Die Datei ist zu groß.")
		return nil, "", false
	}
	data, err := io.ReadAll(io.LimitReader(file, s.config.MaxUploadBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "Die Datei konnte nicht gelesen werden.")
		return nil, "", false
	}
	if int64(len(data)) > s.config.MaxUploadBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "Die Datei ist zu groß.")
		return nil, "", false
	}
	return data, header.Filename, true
}

func (s *Server) acquire(r *http.Request) bool {
	select {
	case s.processing <- struct{}{}:
		return true
	case <-r.Context().Done():
		return false
	}
}

func (s *Server) release() { <-s.processing }

func (s *Server) writeProcessError(w http.ResponseWriter, err error, started time.Time) {
	status, message := processError(err)
	s.logger.Error("image processing failed", "error", err, "duration", time.Since(started))
	writeError(w, status, message)
}

func writeImage(w http.ResponseWriter, result image.Result, width, height int) {
	w.Header().Set("Content-Type", result.ContentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(result.Data)))
	w.Header().Set("X-Image-Width", strconv.Itoa(width))
	w.Header().Set("X-Image-Height", strconv.Itoa(height))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(result.Data)
}

func (s *Server) handleMultipartError(w http.ResponseWriter, err error) {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		writeError(w, http.StatusRequestEntityTooLarge, "Die Datei ist zu groß.")
		return
	}
	writeError(w, http.StatusBadRequest, "Ungültiger Upload. Bitte wählen Sie eine Bilddatei aus.")
}

func parseRequest(r *http.Request) (image.Request, error) {
	mode := r.FormValue("mode")
	var width, height int
	var err error
	if mode != image.ModeConvert {
		if width, err = parseIntField(r, "width"); err != nil {
			return image.Request{}, err
		}
		if height, err = parseIntField(r, "height"); err != nil {
			return image.Request{}, err
		}
	}
	quality, err := parseIntField(r, "quality")
	if err != nil {
		return image.Request{}, err
	}
	stripMetadata := true
	if value := r.FormValue("stripMetadata"); value != "" {
		stripMetadata, err = strconv.ParseBool(value)
		if err != nil {
			return image.Request{}, fmt.Errorf("invalid stripMetadata")
		}
	}
	manualCrop, err := parseManualCrop(r)
	if err != nil {
		return image.Request{}, err
	}
	return image.Request{
		Width: width, Height: height, Mode: mode, Format: r.FormValue("format"), Quality: quality,
		CropX:         defaultValue(r.FormValue("cropX"), "center"),
		CropY:         defaultValue(r.FormValue("cropY"), "center"),
		ManualCrop:    manualCrop.enabled,
		CropLeft:      manualCrop.left,
		CropTop:       manualCrop.top,
		CropWidth:     manualCrop.width,
		CropHeight:    manualCrop.height,
		StripMetadata: stripMetadata,
	}, nil
}

type manualCrop struct {
	enabled                  bool
	left, top, width, height float64
}

func parseManualCrop(r *http.Request) (manualCrop, error) {
	values := []string{r.FormValue("cropLeft"), r.FormValue("cropTop"), r.FormValue("cropWidth"), r.FormValue("cropHeight")}
	empty := 0
	for _, value := range values {
		if value == "" {
			empty++
		}
	}
	if empty == len(values) {
		return manualCrop{}, nil
	}
	if empty != 0 {
		return manualCrop{}, fmt.Errorf("incomplete manual crop")
	}
	parsed := make([]float64, len(values))
	for i, value := range values {
		parsedValue, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return manualCrop{}, fmt.Errorf("invalid manual crop")
		}
		parsed[i] = parsedValue
	}
	return manualCrop{enabled: true, left: parsed[0], top: parsed[1], width: parsed[2], height: parsed[3]}, nil
}

func parseIntField(r *http.Request, name string) (int, error) {
	value := r.FormValue(name)
	if value == "" {
		return 0, fmt.Errorf("missing %s", name)
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("invalid %s", name)
	}
	return parsed, nil
}

func defaultValue(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func requestErrorMessage(error) string {
	return "Bitte geben Sie gültige Werte für Breite, Höhe und Qualität an."
}

func processError(err error) (int, string) {
	switch {
	case errors.Is(err, image.ErrInvalidDimensions):
		return http.StatusBadRequest, "Die Zielauflösung ist ungültig oder zu groß."
	case errors.Is(err, image.ErrInvalidMode), errors.Is(err, image.ErrInvalidFormat), errors.Is(err, image.ErrInvalidQuality), errors.Is(err, image.ErrInvalidCrop), errors.Is(err, image.ErrInvalidManualCrop):
		return http.StatusBadRequest, "Die gewählten Verarbeitungseinstellungen sind ungültig."
	case errors.Is(err, image.ErrTooManyPixels):
		return http.StatusRequestEntityTooLarge, "Das Bild hat zu viele Pixel."
	case errors.Is(err, image.ErrUnsupportedImage):
		return http.StatusUnprocessableEntity, "Dieses Bildformat wird nicht unterstützt oder die Datei ist beschädigt."
	default:
		return http.StatusInternalServerError, "Das Bild konnte nicht verarbeitet werden."
	}
}

func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func outputFilename(original, mode string, result image.Result) string {
	base := strings.TrimSuffix(filepath.Base(original), filepath.Ext(original))
	base = safeLogName(base)
	if base == "" {
		base = "image"
	}
	if mode == image.ModeConvert {
		return fmt.Sprintf("%s.%s", base, result.Extension)
	}
	return fmt.Sprintf("%s-%dx%d.%s", base, result.Width, result.Height, result.Extension)
}

func safeLogName(value string) string {
	var b strings.Builder
	for _, r := range value {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		}
	}
	return strings.Trim(b.String(), ".")
}
