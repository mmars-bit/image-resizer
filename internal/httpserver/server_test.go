package httpserver

import (
	"bytes"
	stdimage "image"
	"image/png"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"image-resizer/internal/image"
)

var pngSignature = []byte("\x89PNG\r\n\x1a\n")

func TestVersion(t *testing.T) {
	server, err := New(
		image.NewProcessor(image.Limits{}),
		Config{MaxUploadBytes: 1, Version: "1.2.3"},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	request := httptest.NewRequest(http.MethodGet, "/api/version", nil)
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want %q", got, "no-store")
	}
	if got := response.Body.String(); got != "{\"version\":\"1.2.3\"}\n" {
		t.Errorf("body = %q", got)
	}
}

func TestFavicon(t *testing.T) {
	server, err := New(
		image.NewProcessor(image.Limits{}),
		Config{MaxUploadBytes: 1, Version: "test"},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	request := httptest.NewRequest(http.MethodGet, "/favicon.png", nil)
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}
	if got := response.Header().Get("Content-Type"); got != "image/png" {
		t.Errorf("Content-Type = %q, want %q", got, "image/png")
	}
	if body := response.Body.Bytes(); len(body) < len(pngSignature) || !bytes.Equal(body[:len(pngSignature)], pngSignature) {
		t.Error("favicon response is not a PNG")
	}
}

func TestConvertDoesNotRequireDimensions(t *testing.T) {
	response := upload(t, "/api/resize", "photo.heic", pngFixture(t), map[string]string{"mode": "convert", "format": "gif", "quality": "85"})
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body)
	}
	if got := response.Header().Get("Content-Type"); got != "image/gif" {
		t.Errorf("Content-Type = %q, want image/gif", got)
	}
	if got := response.Header().Get("Content-Disposition"); got != "attachment; filename=photo.gif" {
		t.Errorf("Content-Disposition = %q", got)
	}
	assertImageSize(t, response, "40", "30")
}

func TestResizeStillRequiresDimensions(t *testing.T) {
	response := upload(t, "/api/resize", "photo.png", pngFixture(t), map[string]string{"mode": "stretch", "format": "png", "quality": "85"})
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusBadRequest)
	}
}

func TestPreview(t *testing.T) {
	response := upload(t, "/api/preview", "photo.png", pngFixture(t), nil)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body)
	}
	if got := response.Header().Get("Content-Type"); got != "image/webp" {
		t.Errorf("Content-Type = %q, want image/webp", got)
	}
	assertImageSize(t, response, "40", "30")
}

func TestPreviewRejectsDamagedFiles(t *testing.T) {
	response := upload(t, "/api/preview", "photo.heic", []byte("not an image"), nil)
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnprocessableEntity)
	}
}

func pngFixture(t *testing.T) []byte {
	t.Helper()
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, stdimage.NewNRGBA(stdimage.Rect(0, 0, 40, 30))); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func upload(t *testing.T, path, filename string, data []byte, fields map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	server, err := New(
		image.NewProcessor(image.Limits{MaxWidth: 1000, MaxHeight: 1000, MaxMegapixels: 1}),
		Config{MaxUploadBytes: 1 << 20, Version: "test"},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
	if err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	for name, value := range fields {
		if err := writer.WriteField(name, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, path, &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	return response
}

func assertImageSize(t *testing.T, response *httptest.ResponseRecorder, width, height string) {
	t.Helper()
	if gotWidth, gotHeight := response.Header().Get("X-Image-Width"), response.Header().Get("X-Image-Height"); gotWidth != width || gotHeight != height {
		t.Errorf("image size = %sx%s, want %sx%s", gotWidth, gotHeight, width, height)
	}
}
