#!/usr/bin/env bash
# OmniHome Kokoro-82M Server-Side Neural TTS Launcher
set -e

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$DIR"

echo "=========================================="
echo " Starting OmniHome Kokoro-82M TTS Server"
echo "=========================================="

if [ -f ".kokoro-venv/bin/python" ]; then
    echo "Running native Kokoro ONNX server (port 8880)..."
    exec .kokoro-venv/bin/python server/scripts/kokoro_server.py
elif command -v docker &> /dev/null && docker ps &> /dev/null; then
    echo "Starting Docker Kokoro-FastAPI container..."
    docker run -d --name kokoro-fastapi -p 8880:8880 --restart unless-stopped ghcr.io/remsky/kokoro-fastapi-cpu:latest 2>/dev/null || docker start kokoro-fastapi
    echo "Kokoro-82M running at http://127.0.0.1:8880"
else
    echo "Error: .kokoro-venv or Docker not found. Run setup first."
    exit 1
fi
