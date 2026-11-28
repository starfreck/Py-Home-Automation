package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

// KokoroVoice represents an available voice profile in Kokoro-82M.
type KokoroVoice struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Gender      string `json:"gender"`
	Accent      string `json:"accent"`
	Description string `json:"description"`
}

// AvailableKokoroVoices returns the official Kokoro-82M supported voices.
func AvailableKokoroVoices() []KokoroVoice {
	return []KokoroVoice{
		// American English - Female
		{ID: "af_heart", Name: "Heart", Gender: "Female", Accent: "US", Description: "Flagship natural voice (Recommended)"},
		{ID: "af_bella", Name: "Bella", Gender: "Female", Accent: "US", Description: "Warm & conversational"},
		{ID: "af_nicole", Name: "Nicole", Gender: "Female", Accent: "US", Description: "Crisp & clear"},
		{ID: "af_aoede", Name: "Aoede", Gender: "Female", Accent: "US", Description: "Melodic & soft"},
		{ID: "af_kore", Name: "Kore", Gender: "Female", Accent: "US", Description: "Direct & focused"},
		{ID: "af_sarah", Name: "Sarah", Gender: "Female", Accent: "US", Description: "Calm & steady"},
		{ID: "af_nova", Name: "Nova", Gender: "Female", Accent: "US", Description: "Energetic & bright"},
		{ID: "af_sky", Name: "Sky", Gender: "Female", Accent: "US", Description: "Airy & gentle"},
		{ID: "af_alloy", Name: "Alloy", Gender: "Female", Accent: "US", Description: "Modern assistant"},
		{ID: "af_jessica", Name: "Jessica", Gender: "Female", Accent: "US", Description: "Smooth & professional"},
		{ID: "af_river", Name: "River", Gender: "Female", Accent: "US", Description: "Mellow & calm"},

		// American English - Male
		{ID: "am_adam", Name: "Adam", Gender: "Male", Accent: "US", Description: "Deep & authoritative"},
		{ID: "am_echo", Name: "Echo", Gender: "Male", Accent: "US", Description: "Natural & clear"},
		{ID: "am_eric", Name: "Eric", Gender: "Male", Accent: "US", Description: "Friendly & casual"},
		{ID: "am_fenrir", Name: "Fenrir", Gender: "Male", Accent: "US", Description: "Resonant & bold"},
		{ID: "am_liam", Name: "Liam", Gender: "Male", Accent: "US", Description: "Youthful & crisp"},
		{ID: "am_michael", Name: "Michael", Gender: "Male", Accent: "US", Description: "Warm broadcast voice"},
		{ID: "am_onyx", Name: "Onyx", Gender: "Male", Accent: "US", Description: "Deep baritone"},
		{ID: "am_puck", Name: "Puck", Gender: "Male", Accent: "US", Description: "Playful & light"},

		// British English - Female
		{ID: "bf_alice", Name: "Alice", Gender: "Female", Accent: "UK", Description: "Refined British RP"},
		{ID: "bf_emma", Name: "Emma", Gender: "Female", Accent: "UK", Description: "Polite & warm"},
		{ID: "bf_isabella", Name: "Isabella", Gender: "Female", Accent: "UK", Description: "Formal & elegant"},

		// British English - Male
		{ID: "bm_george", Name: "George", Gender: "Male", Accent: "UK", Description: "Classic British gentleman"},
		{ID: "bm_fable", Name: "Fable", Gender: "Male", Accent: "UK", Description: "Narrative & rich"},
		{ID: "bm_lewis", Name: "Lewis", Gender: "Male", Accent: "UK", Description: "Crisp BBC-style"},
	}
}

// SynthesizeSpeech requests audio synthesis from Kokoro-82M server.
// Works with standard OpenAI-compatible audio speech endpoints (e.g. Kokoro-FastAPI).
func (s *Service) SynthesizeSpeech(ctx context.Context, endpoint, modelName, voice, text string, speed float64) ([]byte, string, error) {
	if endpoint == "" {
		endpoint = os.Getenv("KOKORO_TTS_URL")
	}
	if endpoint == "" {
		endpoint = "http://127.0.0.1:8880/v1/audio/speech"
	}
	endpoint = strings.Replace(endpoint, "localhost:8880", "127.0.0.1:8880", 1)
	if modelName == "" {
		modelName = "kokoro"
	}
	if voice == "" {
		voice = "af_heart"
	}
	if speed <= 0 {
		speed = 1.0
	}

	payload := map[string]interface{}{
		"model":           modelName,
		"input":           text,
		"voice":           voice,
		"response_format": "mp3",
		"speed":           speed,
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, "", fmt.Errorf("failed to marshal TTS payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, "", fmt.Errorf("failed to create TTS request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	if apiKey := os.Getenv("KOKORO_API_KEY"); apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("Kokoro TTS endpoint unreachable (%s): %w", endpoint, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, "", fmt.Errorf("Kokoro TTS returned status %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "audio/mpeg"
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", fmt.Errorf("failed to read audio response: %w", err)
	}

	return data, contentType, nil
}
