"""OmniHome Edge SQLite Database Engine.

Provides persistent, high-performance local SQLite storage with WAL (Write-Ahead Logging)
mode for edge camera configurations, cached facial recognition profiles, and offline event queueing.
"""

from datetime import datetime, timezone
import json
import logging
import os
from pathlib import Path
import sqlite3
from typing import Any, Dict, List, Optional

logger = logging.getLogger("OmniHomeEdge.DB")


def get_edge_db_path() -> Path:
    env_dir = os.environ.get("OMNIHOME_DIR")
    if env_dir:
        base = Path(env_dir)
    else:
        base = Path.home() / ".omnihome"
    base.mkdir(mode=0o700, parents=True, exist_ok=True)
    return base / "edge.db"


class EdgeDB:
    """Thread-safe SQLite manager for Edge hardware with WAL mode."""

    def __init__(self, db_path: Optional[Path] = None):
        self.db_path = db_path or get_edge_db_path()
        self._init_db()

    def _get_connection(self) -> sqlite3.Connection:
        conn = sqlite3.connect(str(self.db_path), timeout=5.0)
        conn.row_factory = sqlite3.Row
        conn.execute("PRAGMA journal_mode=WAL;")
        conn.execute("PRAGMA synchronous=NORMAL;")
        conn.execute("PRAGMA busy_timeout=5000;")
        return conn

    def _init_db(self):
        with self._get_connection() as conn:
            conn.executescript("""
            CREATE TABLE IF NOT EXISTS cameras (
                id TEXT PRIMARY KEY,
                hub_id TEXT NOT NULL DEFAULT '',
                name TEXT NOT NULL,
                room TEXT NOT NULL,
                source TEXT NOT NULL,
                enabled INTEGER NOT NULL DEFAULT 1,
                face_detection INTEGER NOT NULL DEFAULT 1,
                recording INTEGER NOT NULL DEFAULT 0,
                updated_at TEXT NOT NULL
            );

            CREATE TABLE IF NOT EXISTS face_profiles (
                id TEXT PRIMARY KEY,
                name TEXT NOT NULL,
                role TEXT NOT NULL,
                action_device_id TEXT NOT NULL DEFAULT '',
                action_type TEXT NOT NULL DEFAULT '',
                action_label TEXT NOT NULL DEFAULT '',
                cooldown_sec INTEGER NOT NULL DEFAULT 30,
                confidence REAL NOT NULL DEFAULT 0.0,
                photo_url TEXT NOT NULL DEFAULT '',
                updated_at TEXT NOT NULL
            );

            CREATE TABLE IF NOT EXISTS offline_events (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                event_type TEXT NOT NULL,
                payload_json TEXT NOT NULL,
                created_at TEXT NOT NULL
            );
            """)
            try:
                conn.execute("ALTER TABLE cameras ADD COLUMN hub_id TEXT NOT NULL DEFAULT '';")
            except Exception:
                pass
        logger.info(f"[EdgeDB] SQLite online at {self.db_path} (WAL mode active)")

    # ---------------- CAMERAS ----------------

    def save_camera(self, cam: Dict[str, Any]):
        now = datetime.now(timezone.utc).isoformat()
        with self._get_connection() as conn:
            conn.execute(
                """
                INSERT INTO cameras (id, hub_id, name, room, source, enabled, face_detection, recording, updated_at)
                VALUES (:id, :hub_id, :name, :room, :source, :enabled, :face_detection, :recording, :updated_at)
                ON CONFLICT(id) DO UPDATE SET
                    hub_id=excluded.hub_id,
                    name=excluded.name,
                    room=excluded.room,
                    source=excluded.source,
                    enabled=excluded.enabled,
                    face_detection=excluded.face_detection,
                    recording=excluded.recording,
                    updated_at=excluded.updated_at
                """,
                {
                    "id": str(cam.get("id")),
                    "hub_id": str(cam.get("hub_id", cam.get("edge_id", ""))),
                    "name": str(cam.get("name", "Camera")),
                    "room": str(cam.get("room", "Home")),
                    "source": str(cam.get("source", "0")),
                    "enabled": 1 if cam.get("enabled", True) else 0,
                    "face_detection": 1 if cam.get("face_detection", True) else 0,
                    "recording": 1 if cam.get("recording", False) else 0,
                    "updated_at": now,
                },
            )

    def get_cameras(self) -> List[Dict[str, Any]]:
        with self._get_connection() as conn:
            rows = conn.execute("SELECT * FROM cameras ORDER BY rowid ASC").fetchall()
            return [
                {
                    "id": r["id"],
                    "hub_id": r["hub_id"] if "hub_id" in r.keys() else "",
                    "name": r["name"],
                    "room": r["room"],
                    "source": r["source"],
                    "enabled": bool(r["enabled"]),
                    "face_detection": bool(r["face_detection"]),
                    "recording": bool(r["recording"]),
                    "updated_at": r["updated_at"],
                }
                for r in rows
            ]

    def delete_camera(self, cam_id: str):
        with self._get_connection() as conn:
            conn.execute("DELETE FROM cameras WHERE id = ?", (cam_id,))

    def sync_cameras(self, cameras_list: List[Dict[str, Any]]):
        for cam in cameras_list:
            self.save_camera(cam)

    # ---------------- FACE PROFILES ----------------

    def save_profile(self, p: Dict[str, Any]):
        now = datetime.now(timezone.utc).isoformat()
        with self._get_connection() as conn:
            conn.execute(
                """
                INSERT INTO face_profiles (id, name, role, action_device_id, action_type, action_label, cooldown_sec, confidence, photo_url, updated_at)
                VALUES (:id, :name, :role, :action_device_id, :action_type, :action_label, :cooldown_sec, :confidence, :photo_url, :updated_at)
                ON CONFLICT(id) DO UPDATE SET
                    name=excluded.name,
                    role=excluded.role,
                    action_device_id=excluded.action_device_id,
                    action_type=excluded.action_type,
                    action_label=excluded.action_label,
                    cooldown_sec=excluded.cooldown_sec,
                    confidence=excluded.confidence,
                    photo_url=excluded.photo_url,
                    updated_at=excluded.updated_at
                """,
                {
                    "id": str(p.get("id")),
                    "name": str(p.get("name", "Unknown")),
                    "role": str(p.get("role", "Member")),
                    "action_device_id": str(p.get("action_device_id", "")),
                    "action_type": str(p.get("action_type", "")),
                    "action_label": str(p.get("action_label", "")),
                    "cooldown_sec": int(p.get("cooldown_sec", 30)),
                    "confidence": float(p.get("confidence", 0.0)),
                    "photo_url": str(p.get("photo_url", ""))[:1000],  # Avoid huge strings in local DB
                    "updated_at": now,
                },
            )

    def get_profiles(self) -> List[Dict[str, Any]]:
        with self._get_connection() as conn:
            rows = conn.execute("SELECT * FROM face_profiles ORDER BY rowid ASC").fetchall()
            return [
                {
                    "id": r["id"],
                    "name": r["name"],
                    "role": r["role"],
                    "action_device_id": r["action_device_id"],
                    "action_type": r["action_type"],
                    "action_label": r["action_label"],
                    "cooldown_sec": r["cooldown_sec"],
                    "confidence": r["confidence"],
                    "photo_url": r["photo_url"],
                    "updated_at": r["updated_at"],
                }
                for r in rows
            ]

    def delete_profile(self, profile_id: str):
        with self._get_connection() as conn:
            conn.execute("DELETE FROM face_profiles WHERE id = ?", (profile_id,))

    def sync_profiles(self, profiles_list: List[Dict[str, Any]]):
        for p in profiles_list:
            self.save_profile(p)

    # ---------------- OFFLINE EVENT QUEUE ----------------

    def enqueue_event(self, event_type: str, payload: Dict[str, Any]):
        now = datetime.now(timezone.utc).isoformat()
        with self._get_connection() as conn:
            conn.execute(
                "INSERT INTO offline_events (event_type, payload_json, created_at) VALUES (?, ?, ?)",
                (event_type, json.dumps(payload), now),
            )

    def get_queued_events(self, limit: int = 50) -> List[Dict[str, Any]]:
        with self._get_connection() as conn:
            rows = conn.execute(
                "SELECT id, event_type, payload_json, created_at FROM offline_events ORDER BY id ASC LIMIT ?",
                (limit,),
            ).fetchall()
            res = []
            for r in rows:
                try:
                    payload = json.loads(r["payload_json"])
                except Exception:
                    payload = {}
                res.append({
                    "id": r["id"],
                    "event_type": r["event_type"],
                    "payload": payload,
                    "created_at": r["created_at"],
                })
            return res

    def dequeue_event(self, event_id: int):
        with self._get_connection() as conn:
            conn.execute("DELETE FROM offline_events WHERE id = ?", (event_id,))
