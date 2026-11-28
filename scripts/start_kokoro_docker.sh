#!/usr/bin/env bash
# OmniHome Kokoro-82M TTS Local Server Launcher
# Starts the OpenAI-compatible Kokoro-82M speech container on http://localhost:8880

echo "Starting Kokoro-82M TTS server on port 8880..."
if command -v docker &> /dev/null; then
    docker run -d --name kokoro-fastapi -p 8880:8880 --restart unless-stopped ghcr.io/remsky/kokoro-fastapi-cpu:latest 2>/dev/null || docker start kokoro-fastapi
    echo "Kokoro-82M endpoint active at: http://localhost:8880/v1/audio/speech"
else
    echo "Docker not detected. In-browser Kokoro-82M WebAssembly engine will synthesize audio directly in your browser."
fi
