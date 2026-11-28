import io
import os
import tempfile
import soundfile as sf
from fastapi import FastAPI, HTTPException, Response, UploadFile, File, Form
from pydantic import BaseModel
from kokoro_onnx import Kokoro

app = FastAPI(title="OmniHome Voice Engine (Kokoro-82M TTS & Faster-Whisper STT)")

MODEL_PATH = os.environ.get("KOKORO_MODEL_PATH", "server/models/kokoro/kokoro-v1.0.onnx")
VOICES_PATH = os.environ.get("KOKORO_VOICES_PATH", "server/models/kokoro/voices-v1.0.bin")
WHISPER_MODEL_NAME = os.environ.get("WHISPER_MODEL", "tiny.en")

kokoro_engine = None
whisper_engine = None

def get_engine():
    global kokoro_engine
    if kokoro_engine is None:
        if not os.path.exists(MODEL_PATH) or not os.path.exists(VOICES_PATH):
            raise RuntimeError(f"Kokoro model files missing: {MODEL_PATH} or {VOICES_PATH}")
        print(f"[Kokoro-82M] Loading model from {MODEL_PATH} with {VOICES_PATH}...")
        kokoro_engine = Kokoro(model_path=MODEL_PATH, voices_path=VOICES_PATH)
        print("[Kokoro-82M] Model loaded successfully.")
    return kokoro_engine

def get_whisper():
    global whisper_engine
    if whisper_engine is None:
        from faster_whisper import WhisperModel
        print(f"[Whisper-STT] Loading local faster-whisper model '{WHISPER_MODEL_NAME}' on CPU...")
        whisper_engine = WhisperModel(WHISPER_MODEL_NAME, device="cpu", compute_type="int8")
        print("[Whisper-STT] Model loaded successfully.")
    return whisper_engine

class SpeechRequest(BaseModel):
    model: str = "kokoro"
    input: str
    voice: str = "af_heart"
    response_format: str = "wav"
    speed: float = 1.0

@app.on_event("startup")
def startup_event():
    try:
        get_engine()
    except Exception as e:
        print(f"[Kokoro-82M] Startup initialization warning: {e}")

@app.get("/health")
def health():
    return {
        "status": "ok",
        "tts": kokoro_engine is not None,
        "stt": whisper_engine is not None
    }

@app.get("/v1/audio/voices")
def list_voices():
    engine = get_engine()
    voices = engine.get_voices() if hasattr(engine, "get_voices") else []
    return {"voices": voices}

@app.post("/v1/audio/speech")
def create_speech(req: SpeechRequest):
    text = (req.input or "").strip()
    if not text:
        raise HTTPException(status_code=400, detail="input text is required")

    try:
        engine = get_engine()
        samples, sample_rate = engine.create(
            text,
            voice=req.voice,
            speed=req.speed,
            lang="en-us"
        )
        
        buffer = io.BytesIO()
        sf.write(buffer, samples, sample_rate, format="WAV")
        wav_bytes = buffer.getvalue()
        
        return Response(content=wav_bytes, media_type="audio/wav")
    except Exception as err:
        print(f"[Kokoro-82M] Synthesis failed: {err}")
        raise HTTPException(status_code=500, detail=str(err))

@app.post("/v1/audio/transcriptions")
async def create_transcription(file: UploadFile = File(...), model: str = Form(default="whisper-tiny")):
    try:
        model_stt = get_whisper()
        audio_bytes = await file.read()
        if not audio_bytes:
            raise HTTPException(status_code=400, detail="Empty audio file received")

        with tempfile.NamedTemporaryFile(suffix=".webm", delete=False) as tmp:
            tmp.write(audio_bytes)
            tmp_path = tmp.name

        try:
            segments, info = model_stt.transcribe(tmp_path, beam_size=2, language="en")
            transcript_text = " ".join([seg.text.strip() for seg in segments]).strip()
            return {"text": transcript_text, "language": info.language, "duration": info.duration}
        finally:
            if os.path.exists(tmp_path):
                os.remove(tmp_path)
    except Exception as e:
        print(f"[Whisper-STT] Transcription error: {e}")
        raise HTTPException(status_code=500, detail=str(e))

if __name__ == "__main__":
    import uvicorn
    port = int(os.environ.get("KOKORO_PORT", "8880"))
    uvicorn.run(app, host="127.0.0.1", port=port, log_level="info")
