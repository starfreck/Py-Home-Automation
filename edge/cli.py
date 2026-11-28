#!/usr/bin/env python3
"""OmniHome Edge Device CLI.

Provides command-line interface for edge hardware (Raspberry Pi / Linux):
  - omnihome-edge login     Authenticate tenant and store secure credentials
  - omnihome-edge logout    Clear stored credentials
  - omnihome-edge status    Display local hardware & cloud connection status
  - omnihome-edge start     Launch edge daemon tunnel & stream telemetry
  - omnihome-edge devices   List authenticated tenant devices and GPIO pins
  - omnihome-edge pin-test  Direct manual GPIO pin actuation
"""

import argparse
import asyncio
import getpass
import json
import logging
import os
import platform
import signal
import socket
import sys
import time
from typing import Optional
import urllib.error
import urllib.request
import webbrowser

from edge import config
from edge.camera import EdgeCamera, HAS_OPENCV, FACE_CASCADE_PATH, EYE_CASCADE_PATH
from edge.hardware import EdgeHardware, HAS_RPI_GPIO

# Configure root logger
logging.basicConfig(
    level=logging.INFO,
    format="%(asctime)s [%(levelname)s] (EdgeCLI) %(message)s",
    datefmt="%Y-%m-%d %H:%M:%S",
)
logger = logging.getLogger("OmniHomeEdge")


def _http_request(url: str, method: str = "GET", data: Optional[dict] = None, token: Optional[str] = None):
    """Zero-dependency HTTP client using standard library urllib."""
    headers = {"Content-Type": "application/json"}
    if token:
        headers["Authorization"] = f"Bearer {token}"

    req_data = json.dumps(data).encode("utf-8") if data is not None else None
    req = urllib.request.Request(url, data=req_data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=10) as resp:
            content = resp.read().decode("utf-8")
            if content:
                return json.loads(content)
            return {}
    except urllib.error.HTTPError as e:
        error_body = e.read().decode("utf-8")
        try:
            err_json = json.loads(error_body)
            msg = err_json.get("error", error_body)
        except Exception:
            msg = error_body
        raise RuntimeError(f"HTTP {e.code}: {msg}")
    except urllib.error.URLError as e:
        raise RuntimeError(f"Network error: {e.reason}")


# ===================== COMMAND: LOGIN =====================

def _cmd_login_direct(args, cloud_url, email, password, register_mode):
    """Fallback: Direct credential authentication."""
    print("\n" + "=" * 55)
    print("      OmniHome Edge Direct Credential Login      ")
    print("=" * 55)
    print(f"Cloud Gateway: {cloud_url}\n")

    if not email:
        email = input("Tenant Email: ").strip()
    if not password:
        password = getpass.getpass("Password: ").strip()

    if not email or not password:
        print("Error: Email and password are required.")
        sys.exit(1)

    endpoint = f"{cloud_url}/api/auth/register" if register_mode else f"{cloud_url}/api/auth/login"
    payload = {"email": email, "password": password}
    if register_mode:
        name = input("Your Name (or press Enter for Edge User): ").strip() or "Edge User"
        payload["name"] = name

    try:
        print(f"Authenticating with {cloud_url}...")
        resp = _http_request(endpoint, method="POST", data=payload)
        token = resp.get("token")
        user = resp.get("user", {})

        if not token:
            print("Login failed: Cloud server did not return a valid JWT.")
            sys.exit(1)

        config.save_config({
            "cloud_url": cloud_url,
            "token": token,
            "user": user,
            "fingerprint": config.get_machine_fingerprint(),
            "login_time": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        })

        print("\n[SUCCESS] Authentication verified!")
        print(f"  User ID:    {user.get('id')}")
        print(f"  User Name:  {user.get('name')}")
        print(f"  Email:      {user.get('email')}")
        print("\nYou can now start the edge daemon using:")
        print("  omnihome-edge start\n")
    except Exception as e:
        print(f"\n[ERROR] Authentication failed: {e}\n")
        sys.exit(1)


def cmd_login(args):
    """Authenticate edge device to OmniHome Cloud via Web Link authorization or direct credentials."""
    cloud_url = (args.cloud or config.get_cloud_url()).rstrip("/")
    email = args.email
    password = args.password
    register_mode = args.register

    # Direct email/password authentication if explicitly provided via CLI arguments
    if email or password:
        _cmd_login_direct(args, cloud_url, email, password, register_mode)
        return

    # Interactive Browser Link Authorization Flow (RFC 8628 Device Authorization)
    fingerprint = config.get_machine_fingerprint()
    hostname = socket.gethostname()
    platform_str = f"{platform.system()} ({platform.machine()})"

    print("\n" + "=" * 65)
    print("         OmniHome Edge Device Web Authentication         ")
    print("=" * 65)
    print(f"Cloud Gateway:        {cloud_url}")
    print(f"Machine Fingerprint:  {fingerprint}")
    print(f"System Node:          {hostname} • {platform_str}\n")

    try:
        init_res = _http_request(f"{cloud_url}/api/auth/device/code", method="POST", data={
            "fingerprint": fingerprint,
            "hostname": hostname,
            "platform": platform_str,
        })
    except Exception as e:
        print(f"[ERROR] Could not reach Cloud Gateway at {cloud_url}: {e}\n")
        print("Tip: If you prefer email/password login, run: omnihome-edge login --email <email>")
        sys.exit(1)

    device_code = init_res.get("device_code")
    user_code = init_res.get("user_code")
    verify_url = init_res.get("verification_uri") or f"{cloud_url}/device?code={user_code}"
    interval = init_res.get("interval", 2)
    expires_in = init_res.get("expires_in", 300)

    print(f"To link and enroll this edge hardware, open this link in your browser:")
    print(f"\n   👉  {verify_url}\n")
    print(f"Confirmation Code:    [ {user_code} ]")
    print("-" * 65)
    print("Opening browser automatically... Waiting for confirmation (Ctrl+C to cancel)...")

    try:
        webbrowser.open(verify_url)
    except Exception:
        pass

    start_time = time.time()
    spinner = ["⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"]
    idx = 0

    while time.time() - start_time < expires_in:
        time.sleep(interval)
        idx = (idx + 1) % len(spinner)
        sys.stdout.write(f"\r{spinner[idx]} Waiting for browser approval on {verify_url}...")
        sys.stdout.flush()

        try:
            poll_res = _http_request(f"{cloud_url}/api/auth/device/token", method="POST", data={
                "device_code": device_code,
            })
            status = poll_res.get("status")
            if status == "approved":
                token = poll_res.get("token")
                hub_id = poll_res.get("hub_id")
                hub_name = poll_res.get("hub_name")
                user = poll_res.get("user", {})

                config.save_config({
                    "cloud_url": cloud_url,
                    "token": token,
                    "user": user,
                    "edge_id": hub_id,
                    "edge_name": hub_name,
                    "fingerprint": fingerprint,
                    "login_time": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
                })

                sys.stdout.write("\r" + " " * 80 + "\r")
                print("\n[SUCCESS] Edge device successfully authenticated & linked!")
                print(f"  Hub Identifier: {hub_id}")
                print(f"  Friendly Name:  {hub_name}")
                print(f"  Tenant Account: {user.get('name')} <{user.get('email')}> (ID: {user.get('id')})")
                print(f"  Config Saved:   ~/.omnihome/edge_config.json (0600)")
                print("\nYou can now start the hardware daemon:")
                print("  omnihome-edge start\n")
                return
            elif status == "expired":
                sys.stdout.write("\r" + " " * 80 + "\r")
                print("\n[EXPIRED] Authorization session expired. Please re-run 'omnihome-edge login'.\n")
                sys.exit(1)
        except Exception:
            pass

    sys.stdout.write("\r" + " " * 80 + "\r")
    print("\n[TIMEOUT] Authorization timed out after 5 minutes.\n")
    sys.exit(1)


# ===================== COMMAND: LOGOUT =====================

def cmd_logout(args):
    """Clear edge credentials."""
    config.clear_config()
    print("\n[SUCCESS] Logged out. Stored edge credentials cleared from disk.\n")


# ===================== COMMAND: STATUS =====================

def cmd_status(args):
    """Inspect edge hardware and cloud connectivity."""
    print("\n" + "=" * 55)
    print("             OmniHome Edge Device Status             ")
    print("=" * 55)

    token = config.get_token()
    cloud_url = config.get_cloud_url()
    user = config.get_user()

    print(f"Cloud URL:       {cloud_url}")
    print(f"Authenticated:   {'YES' if token else 'NO (Run: omnihome-edge login)'}")
    if user:
        print(f"User:            {user.get('name')} <{user.get('email')}> (ID: {user.get('id')})")

    # Hardware stats
    hw = EdgeHardware()
    telemetry = hw.get_telemetry()
    print("\n[Hardware Telemetry]")
    print(f"  GPIO Driver:   {'RPi.GPIO (Physical)' if HAS_RPI_GPIO else 'Virtual Emulation Mode'}")
    print(f"  CPU Temp:      {telemetry['cpu_temp']} °C")
    print(f"  CPU Load:      {telemetry['cpu_usage']} %")
    print(f"  Memory Usage:  {telemetry['memory_usage']} %")
    print(f"  Power Draw:    {telemetry['total_watts']} W")

    # Cloud Gateway reachability
    print("\n[Cloud Gateway Reachability]")
    try:
        sys_status = _http_request(f"{cloud_url}/api/status", token=token)
        print(f"  Status:        ONLINE (HTTP 200 OK)")
        print(f"  Gateway Hub:   {sys_status.get('gateway')}")
        print(f"  Version:       {sys_status.get('version')}")
        print(f"  Edge Linked:   {'Connected' if sys_status.get('edge_connected') else 'Waiting for daemon connection'}")
        print(f"  Devices Total: {sys_status.get('devices_count')}")
    except Exception as e:
        print(f"  Status:        OFFLINE or Unreachable ({e})")

    print("=" * 55 + "\n")


# ===================== COMMAND: DEVICES =====================

def cmd_devices(args):
    """List tenant devices from the cloud."""
    token = config.get_token()
    if not token:
        print("Error: Not logged in. Run 'omnihome-edge login' first.")
        sys.exit(1)

    cloud_url = config.get_cloud_url()
    try:
        devices = _http_request(f"{cloud_url}/api/devices", token=token)
        print("\n" + "=" * 65)
        print(f"{'ID':<12} {'NAME':<24} {'TYPE':<10} {'GPIO':<6} {'STATE':<8}")
        print("=" * 65)
        for d in devices:
            state_str = "ON" if d.get("state") else "OFF"
            gpio_str = str(d.get("gpio_pin", "-"))
            print(f"{d.get('id', ''):<12} {d.get('name', ''):<24} {d.get('type', ''):<10} {gpio_str:<6} {state_str:<8}")
        print("=" * 65 + "\n")
    except Exception as e:
        print(f"Error fetching devices: {e}")
        sys.exit(1)


# ===================== COMMAND: PIN-TEST =====================

def cmd_pin_test(args):
    """Test a physical GPIO pin directly on the edge hardware."""
    pin = args.pin
    state = args.state.lower() in ("1", "on", "true", "high")

    hw = EdgeHardware(mock_mode=args.mock)
    hw.setup_pin(pin)
    ok = hw.write_pin(pin, state)
    if ok:
        print(f"[SUCCESS] Pin GPIO {pin} set to {'ON (HIGH)' if state else 'OFF (LOW)'}.")
    else:
        print(f"[FAILED] Failed to actuate Pin GPIO {pin}.")


# ===================== COMMAND: CAMERA =====================

def cmd_camera_status(args):
    """Display camera hardware and face recognition diagnostic status."""
    cam_cfg = config.get_camera_config()
    print("\n" + "=" * 55)
    print("        OmniHome Edge Camera & Vision Status         ")
    print("=" * 55)
    print(f"Vision Engine:    {'OpenCV (cv2)' if HAS_OPENCV else 'Unavailable (pip install opencv-python-headless)'}")
    print(f"Face Model:       {'LOADED (' + str(FACE_CASCADE_PATH.name) + ')' if FACE_CASCADE_PATH.exists() else 'MISSING'}")
    print(f"Camera Enabled:   {'YES' if cam_cfg.get('enabled') else 'NO'}")
    print(f"Camera Source:    {cam_cfg.get('source')} (Default: 0 / /dev/video0)")
    print(f"Face Detection:   {'ACTIVE' if cam_cfg.get('face_detection') else 'DISABLED'}")
    print(f"Alert Cooldown:   {cam_cfg.get('cooldown')} seconds")
    print(f"Frame Dimensions: {cam_cfg.get('width')}x{cam_cfg.get('height')}")

    # Check physical V4L2 devices
    v4l_devs = [f"/dev/{f}" for f in os.listdir("/dev") if f.startswith("video")] if os.path.exists("/dev") else []
    print(f"Physical Devices: {', '.join(sorted(v4l_devs)) if v4l_devs else 'No V4L2 video devices detected'}")
    print("=" * 55 + "\n")


def cmd_camera_test(args):
    """Test camera capture, run face detection, and save sample snapshot."""
    cam_cfg = config.get_camera_config()
    source = args.source if args.source is not None else cam_cfg.get("source", 0)
    output_file = args.output or "edge_camera_test.jpg"

    print(f"\nInitializing camera test on source '{source}'...")
    cam = EdgeCamera(
        source=source,
        width=cam_cfg.get("width", 640),
        height=cam_cfg.get("height", 480),
        face_detection=True,
    )
    cam.open()

    print(f"Capture Mode:     {'PHYSICAL HARDWARE' if not cam.is_synthetic else 'SYNTHETIC EMULATION'}")
    snap = cam.capture_snapshot(annotate=True, detect_faces=True)
    faces = snap.get("faces", [])
    data_url = snap.get("data_url", "")

    print(f"Snapshot ID:      {snap.get('id')}")
    print(f"Resolution:       {snap.get('width')}x{snap.get('height')}")
    print(f"Faces Detected:   {len(faces)}")
    for i, f in enumerate(faces):
        print(f"  - Face #{i+1}: X={f['x']}, Y={f['y']}, Width={f['width']}, Height={f['height']}")

    # Save to disk if OpenCV available
    if HAS_OPENCV and data_url.startswith("data:image/jpeg;base64,"):
        import base64
        raw_b64 = data_url.split(",", 1)[1]
        with open(output_file, "wb") as f:
            f.write(base64.b64decode(raw_b64))
        print(f"Snapshot Saved:   {os.path.abspath(output_file)}")

    cam.release()
    print("\n[SUCCESS] Camera diagnostic capture complete!\n")


def cmd_camera_set_source(args):
    """Update camera input source in edge configuration."""
    source = args.source
    config.update_camera_config({"source": source})
    print(f"\n[SUCCESS] Edge camera source updated to: '{source}'\n")


def cmd_camera_toggle_detection(args):
    """Toggle real-time face detection on or off."""
    cam_cfg = config.get_camera_config()
    current = cam_cfg.get("face_detection", True)
    new_state = not current if args.state is None else (args.state.lower() in ("1", "true", "on", "enable"))
    config.update_camera_config({"face_detection": new_state})
    print(f"\n[SUCCESS] Face detection {'ENABLED' if new_state else 'DISABLED'}.\n")


def cmd_face_list(args):
    """List enrolled face recognition profiles and automated trigger rules."""
    token = config.get_token()
    if not token:
        print("Error: Not logged in. Run 'omnihome-edge login' first.")
        sys.exit(1)

    cloud_url = config.get_cloud_url()
    try:
        profiles = _http_request(f"{cloud_url}/api/camera/profiles", token=token)
        print("\n" + "=" * 70)
        print("                 Enrolled Face Profiles & Trigger Rules                 ")
        print("=" * 70)
        print(f"{'ID':<14} {'NAME':<16} {'ROLE':<18} {'AUTOMATED ACTION':<22}")
        print("-" * 70)
        for p in profiles:
            action_desc = p.get("action_label") or (p.get("action_type", "None") + " " + p.get("action_device_id", ""))
            print(f"{p.get('id', ''):<14} {p.get('name', ''):<16} {p.get('role', 'Resident'):<18} {action_desc:<22}")
        print("=" * 70 + "\n")
    except Exception as e:
        print(f"Error fetching face profiles: {e}")
        sys.exit(1)


def cmd_face_add(args):
    """Enroll a new face profile with an automated action rule."""
    token = config.get_token()
    if not token:
        print("Error: Not logged in. Run 'omnihome-edge login' first.")
        sys.exit(1)

    cloud_url = config.get_cloud_url()
    name = args.name
    role = args.role or "Family"
    device_id = args.device or "device-6"
    action_type = args.action or "turn_on"
    action_label = args.label or f"Activate {device_id}"

    photo_b64 = ""
    if args.photo and os.path.exists(args.photo):
        import base64
        with open(args.photo, "rb") as f:
            raw = f.read()
            photo_b64 = f"data:image/jpeg;base64,{base64.b64encode(raw).decode('utf-8')}"

    payload = {
        "name": name,
        "role": role,
        "action_device_id": device_id,
        "action_type": action_type,
        "action_label": action_label,
        "photo_url": photo_b64,
        "cooldown_sec": args.cooldown or 30,
    }

    try:
        res = _http_request(f"{cloud_url}/api/camera/profiles", method="POST", data=payload, token=token)
        print("\n[SUCCESS] Enrolled face profile:")
        print(f"  ID:     {res.get('id')}")
        print(f"  Name:   {res.get('name')}")
        print(f"  Role:   {res.get('role')}")
        print(f"  Action: {res.get('action_label')}\n")
    except Exception as e:
        print(f"Failed to enroll face profile: {e}")
        sys.exit(1)


def cmd_face_del(args):
    """Delete an enrolled face profile."""
    token = config.get_token()
    if not token:
        print("Error: Not logged in. Run 'omnihome-edge login' first.")
        sys.exit(1)

    cloud_url = config.get_cloud_url()
    profile_id = args.id
    try:
        _http_request(f"{cloud_url}/api/camera/profiles/{profile_id}", method="DELETE", token=token)
        print(f"\n[SUCCESS] Removed face profile '{profile_id}' from registry.\n")
    except Exception as e:
        print(f"Failed to delete face profile: {e}")
        sys.exit(1)


# ===================== COMMAND: START (DAEMON) =====================



def cmd_start(args):
    """Run edge tunnel daemon connecting edge hardware to Cloud Gateway."""
    token = config.get_token()
    if not token:
        print("\n[ERROR] Authentication required!")
        print("Please authenticate this edge device first by running:")
        print("  omnihome-edge login [--cloud <url>] [--email <email>]\n")
        sys.exit(1)

    cloud_url = (args.cloud or config.get_cloud_url()).rstrip("/")
    hub_id = args.hub_id
    hub_name = args.name
    mock_mode = args.mock
    interval = args.interval

    user = config.get_user() or {}
    print("\n" + "=" * 55)
    print("       OmniHome Edge Hardware Daemon Running        ")
    print("=" * 55)
    print(f"Tenant:         {user.get('name', 'User')} ({user.get('email', 'unknown')})")
    print(f"Hub ID:         {hub_id or config.get_edge_id()}")
    if hub_name:
        print(f"Hub Name:       {hub_name}")
    print(f"Cloud Gateway:  {cloud_url}")
    print(f"Hardware Mode:  {'Virtual Mock' if mock_mode or not HAS_RPI_GPIO else 'Physical Raspberry Pi GPIO'}")
    print(f"Telemetry Rate: Every {interval} seconds")
    print("=" * 55 + "\n")

    try:
        from edge.client import EdgeTunnelClient
    except ImportError as e:
        logger.error(f"Cannot start tunnel daemon: {e}. Please run: pip install -r edge/requirements.txt")
        sys.exit(1)

    client = EdgeTunnelClient(
        cloud_url=cloud_url,
        token=token,
        hub_id=hub_id,
        hub_name=hub_name,
        mock_mode=mock_mode,
        telemetry_interval=interval,
    )

    def shutdown(sig, frame):
        logger.info("Received stop signal. Shutting down edge daemon...")
        client.stop()
        sys.exit(0)

    signal.signal(signal.SIGINT, shutdown)
    signal.signal(signal.SIGTERM, shutdown)

    try:
        asyncio.run(client.run())
    except (KeyboardInterrupt, SystemExit):
        client.stop()


# ===================== MAIN PARSER =====================

def build_parser():
    parser = argparse.ArgumentParser(
        prog="omnihome-edge",
        description="OmniHome Edge Device CLI for Raspberry Pi & Linux hardware nodes",
    )
    subparsers = parser.add_subparsers(dest="command", help="Available commands")

    # login
    p_login = subparsers.add_parser("login", help="Authenticate edge device with cloud tenant credentials")
    p_login.add_argument("--cloud", help="OmniHome Cloud Gateway URL (e.g. http://localhost:8080)")
    p_login.add_argument("--email", help="Tenant email address")
    p_login.add_argument("--password", help="Tenant password")
    p_login.add_argument("--register", action="store_true", help="Register a new tenant account")
    p_login.set_defaults(func=cmd_login)

    # logout
    p_logout = subparsers.add_parser("logout", help="Clear stored credentials")
    p_logout.set_defaults(func=cmd_logout)

    # status
    p_status = subparsers.add_parser("status", help="Inspect edge hardware & cloud link status")
    p_status.set_defaults(func=cmd_status)

    # devices
    p_dev = subparsers.add_parser("devices", help="List tenant devices and configured GPIO channels")
    p_dev.set_defaults(func=cmd_devices)

    # pin-test
    p_pin = subparsers.add_parser("pin-test", help="Directly actuate a GPIO pin for diagnostics")
    p_pin.add_argument("pin", type=int, help="BCM GPIO pin number (e.g. 17)")
    p_pin.add_argument("state", help="Target state: 'on', 'off', '1', '0'")
    p_pin.add_argument("--mock", action="store_true", help="Test in virtual simulation mode")
    p_pin.set_defaults(func=cmd_pin_test)

    # camera commands
    p_cam_status = subparsers.add_parser("cam-status", help="Inspect edge camera and face recognition status")
    p_cam_status.set_defaults(func=cmd_camera_status)

    p_cam_test = subparsers.add_parser("cam-test", help="Capture snapshot and run face detection test")
    p_cam_test.add_argument("--source", help="Camera source (index e.g. 0, path e.g. /dev/video0, or URL)")
    p_cam_test.add_argument("--output", help="Output JPEG path (default: edge_camera_test.jpg)")
    p_cam_test.set_defaults(func=cmd_camera_test)

    p_cam_src = subparsers.add_parser("cam-source", help="Set camera source in edge configuration")
    p_cam_src.add_argument("source", help="Camera source (e.g. 0, /dev/video0, or stream URL)")
    p_cam_src.set_defaults(func=cmd_camera_set_source)

    p_cam_toggle = subparsers.add_parser("cam-detection", help="Toggle or set real-time face detection")
    p_cam_toggle.add_argument("--state", help="'on'/'enable' or 'off'/'disable' (default toggles)")
    p_cam_toggle.set_defaults(func=cmd_camera_toggle_detection)

    # Face Profiles & Tagging
    p_face_list = subparsers.add_parser("face-list", help="List enrolled face profiles and automated actions")
    p_face_list.set_defaults(func=cmd_face_list)

    p_face_add = subparsers.add_parser("face-add", help="Enroll a new face profile with an automated action")
    p_face_add.add_argument("--name", required=True, help="Person name (e.g. 'Alice')")
    p_face_add.add_argument("--role", default="Family", help="Role (e.g. 'Family', 'Resident')")
    p_face_add.add_argument("--device", default="device-6", help="Target device ID to trigger (default: device-6)")
    p_face_add.add_argument("--action", default="turn_on", help="Action type ('turn_on', 'turn_off', 'toggle', 'scene')")
    p_face_add.add_argument("--label", help="Descriptive action label (e.g. 'Unlock Front Door')")
    p_face_add.add_argument("--photo", help="Path to reference face JPEG/PNG image")
    p_face_add.add_argument("--cooldown", type=int, default=30, help="Action cooldown seconds (default: 30)")
    p_face_add.set_defaults(func=cmd_face_add)

    p_face_del = subparsers.add_parser("face-del", help="Remove an enrolled face profile")
    p_face_del.add_argument("id", help="Profile ID (e.g. 'prof-alice')")
    p_face_del.set_defaults(func=cmd_face_del)

    # start
    p_start = subparsers.add_parser("start", help="Start edge hardware daemon and reverse tunnel")
    p_start.add_argument("--cloud", help="Override Cloud Gateway URL")
    p_start.add_argument("--hub-id", help="Edge hardware hub identifier (default: host-based)")
    p_start.add_argument("--name", help="Friendly edge hub name (e.g. 'Living Room Hub')")
    p_start.add_argument("--mock", action="store_true", help="Force virtual simulation mode")
    p_start.add_argument("--interval", type=int, default=3, help="Telemetry reporting interval (default: 3s)")
    p_start.set_defaults(func=cmd_start)

    return parser


def main():
    parser = build_parser()
    args = parser.parse_args()
    if hasattr(args, "func"):
        args.func(args)
    else:
        parser.print_help()


if __name__ == "__main__":
    main()
