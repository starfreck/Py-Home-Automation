"""OmniHome Edge Configuration Management.

Stores credentials and device tokens securely in ~/.omnihome/edge_config.json
with strict 0600 file permissions to prevent unauthorized read/write access.
"""

import hashlib
import json
import os
import platform
import stat
import subprocess
import uuid
from pathlib import Path
from typing import Any, Dict, Optional

def get_config_dir() -> Path:
    env_dir = os.environ.get("OMNIHOME_DIR")
    if env_dir:
        return Path(env_dir)
    return Path.home() / ".omnihome"

CONFIG_DIR = get_config_dir()
CONFIG_FILE = CONFIG_DIR / "edge_config.json"
DEFAULT_CLOUD_URL = "http://localhost:8080"


def get_config_file() -> Path:
    return get_config_dir() / "edge_config.json"


def _ensure_dir():
    d = get_config_dir()
    if not d.exists():
        d.mkdir(mode=0o700, parents=True, exist_ok=True)
    else:
        # Enforce 0700 on the directory
        try:
            os.chmod(d, 0o700)
        except OSError:
            pass


def load_config() -> Dict[str, Any]:
    """Load configuration from disk. Returns empty dict if file does not exist."""
    _ensure_dir()
    cfg_file = get_config_file()
    if not cfg_file.exists():
        return {}
    try:
        with open(cfg_file, "r", encoding="utf-8") as f:
            return json.load(f)
    except Exception:
        return {}


def save_config(data: Dict[str, Any]) -> None:
    """Save configuration to disk with strict 0600 permissions."""
    _ensure_dir()
    d = get_config_dir()
    cfg_file = get_config_file()
    # Write to a temporary file then replace to ensure atomic write
    temp_file = d / "edge_config.tmp"
    with open(temp_file, "w", encoding="utf-8") as f:
        json.dump(data, f, indent=2)
    
    # Enforce strict 0600 (read/write only by owner)
    os.chmod(temp_file, stat.S_IRUSR | stat.S_IWUSR)
    temp_file.replace(cfg_file)
    os.chmod(cfg_file, stat.S_IRUSR | stat.S_IWUSR)


def clear_config() -> None:
    """Remove configuration file."""
    cfg_file = get_config_file()
    if cfg_file.exists():
        try:
            cfg_file.unlink()
        except OSError:
            pass


def clear_config() -> None:
    """Remove configuration file."""
    if CONFIG_FILE.exists():
        try:
            CONFIG_FILE.unlink()
        except OSError:
            pass


def get_token() -> Optional[str]:
    """Retrieve saved JWT authentication token."""
    cfg = load_config()
    return cfg.get("token")


def get_cloud_url() -> str:
    """Retrieve configured cloud URL."""
    cfg = load_config()
    return cfg.get("cloud_url", DEFAULT_CLOUD_URL).rstrip("/")


def get_user() -> Optional[Dict[str, Any]]:
    """Retrieve saved user information."""
    cfg = load_config()
    return cfg.get("user")


def is_authenticated() -> bool:
    """Check if valid token exists."""
    token = get_token()
    return bool(token and len(token) > 10)


def get_camera_config() -> Dict[str, Any]:
    """Retrieve edge camera & face recognition settings."""
    cfg = load_config()
    return {
        "enabled": cfg.get("camera_enabled", True),
        "source": cfg.get("camera_source", "0"),
        "face_detection": cfg.get("camera_face_detection", True),
        "cooldown": float(cfg.get("camera_cooldown", 5.0)),
        "width": int(cfg.get("camera_width", 640)),
        "height": int(cfg.get("camera_height", 480)),
    }


def update_camera_config(updates: Dict[str, Any]) -> None:
    """Save camera settings into edge_config.json."""
    cfg = load_config()
    for k, v in updates.items():
        cfg[f"camera_{k}"] = v
    save_config(cfg)


def get_edge_id() -> str:
    """Retrieve unique Edge/Hub ID (e.g. edge-home-01, edge-office-01). Defaults to 'edge-home-01'."""
    env_id = os.environ.get("EDGE_ID")
    if env_id:
        return env_id
    cfg = load_config()
    return cfg.get("edge_id", "edge-home-01")


def get_edge_name() -> str:
    """Retrieve human-friendly name for this Edge Device."""
    env_name = os.environ.get("EDGE_NAME")
    if env_name:
        return env_name
    cfg = load_config()
    return cfg.get("edge_name", "Home Hub")


def set_edge_identity(edge_id: str, edge_name: str) -> None:
    """Persist edge identifier and display name."""
    cfg = load_config()
    cfg["edge_id"] = edge_id
    cfg["edge_name"] = edge_name
    save_config(cfg)


def get_machine_fingerprint() -> str:
    """Derives a stable, unique machine hardware identifier across Linux/Raspberry Pi, macOS, and Windows."""
    raw_id = ""
    system = platform.system().lower()

    if system == "linux":
        # 1. Systemd machine-id (Raspberry Pi OS, Debian, Ubuntu)
        for p in ("/etc/machine-id", "/var/lib/dbus/machine-id"):
            if os.path.exists(p):
                try:
                    with open(p, "r") as f:
                        content = f.read().strip()
                        if content:
                            raw_id = content
                            break
                except Exception:
                    pass

        # 2. Raspberry Pi hardware serial from /proc/cpuinfo
        if not raw_id and os.path.exists("/proc/cpuinfo"):
            try:
                with open("/proc/cpuinfo", "r") as f:
                    for line in f:
                        if line.startswith("Serial"):
                            parts = line.split(":")
                            if len(parts) == 2:
                                s = parts[1].strip()
                                if s and s != "0000000000000000":
                                    raw_id = f"rpi-{s}"
                                    break
            except Exception:
                pass

    elif system == "darwin":
        # macOS IOPlatformUUID
        try:
            out = subprocess.check_output(["ioreg", "-rd1", "-c", "IOPlatformExpertDevice"], stderr=subprocess.DEVNULL).decode()
            for line in out.splitlines():
                if "IOPlatformUUID" in line:
                    raw_id = line.split("=")[-1].replace('"', "").strip()
                    break
        except Exception:
            pass

    elif system == "windows":
        # Windows Cryptography MachineGuid
        try:
            import winreg
            with winreg.OpenKey(winreg.HKEY_LOCAL_MACHINE, r"SOFTWARE\Microsoft\Cryptography") as key:
                raw_id, _ = winreg.QueryValueEx(key, "MachineGuid")
        except Exception:
            pass

    # Fallback to persistent disk cache or UUID
    cfg_dir = get_config_dir()
    cache_file = cfg_dir / "device_fingerprint"
    if not raw_id:
        if cache_file.exists():
            try:
                raw_id = cache_file.read_text().strip()
            except Exception:
                pass

    if not raw_id:
        node = uuid.getnode()
        raw_id = f"node-{node}-{platform.node()}"
        try:
            _ensure_dir()
            cache_file.write_text(raw_id)
        except Exception:
            pass

    h = hashlib.sha256(f"omnihome:{raw_id}".encode()).hexdigest()[:12]
    machine = platform.machine().lower()
    prefix = "rpi" if (system == "linux" and ("arm" in machine or "aarch" in machine)) else ("mac" if system == "darwin" else ("win" if system == "windows" else "edge"))
    return f"{prefix}-{h}"


