package ai

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"
)

func TestAvailableKokoroVoices(t *testing.T) {
	voices := AvailableKokoroVoices()
	if len(voices) == 0 {
		t.Fatalf("expected Kokoro-82M voices to be non-empty")
	}

	foundHeart := false
	for _, v := range voices {
		if v.ID == "af_heart" {
			foundHeart = true
			if v.Gender != "Female" || v.Accent != "US" {
				t.Errorf("af_heart metadata mismatch: %+v", v)
			}
		}
	}
	if !foundHeart {
		t.Errorf("af_heart (flagship voice) not found in Kokoro voice catalog")
	}
}

type roundTripFunc func(req *http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestSynthesizeSpeechMock(t *testing.T) {
	fakeAudio := []byte{0xFF, 0xFB, 0x90, 0x64} // Dummy MP3 sync frame

	svc := NewService()
	svc.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header: http.Header{
				"Content-Type": []string{"audio/mpeg"},
			},
			Body: io.NopCloser(bytes.NewReader(fakeAudio)),
		}, nil
	})

	ctx := context.Background()
	audio, contentType, err := svc.SynthesizeSpeech(ctx, "http://localhost:8880/v1/audio/speech", "kokoro", "af_heart", "Test phrase", 1.0)
	if err != nil {
		t.Fatalf("SynthesizeSpeech failed: %v", err)
	}
	if contentType != "audio/mpeg" {
		t.Errorf("expected audio/mpeg, got %s", contentType)
	}
	if len(audio) != len(fakeAudio) {
		t.Errorf("expected %d bytes, got %d", len(fakeAudio), len(audio))
	}
}
