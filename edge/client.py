"""OmniHome Edge Reverse Tunnel WebSocket Client.

Maintains an outbound persistent WebSocket connection to the OmniHome Cloud:
  /ws/edge?token=<jwt>&hub_id=<hub_id>

Since edge devices (e.g. Raspberry Pi) are typically behind NATs and firewalls,
outbound reverse tunneling allows the Cloud to dispatch real-time actuation
commands without requiring port forwarding or opening edge firewall ports.
"""

import asyncio
import json
import logging
import socket
import time
from typing import Any, Dict, List, Optional
import urllib.parse
import urllib.request
import websockets

from edge.camera import EdgeCamera
from edge.config import get_camera_config
from edge.db import EdgeDB
from edge.hardware import EdgeHardware

logger = logging.getLogger("OmniHomeEdge.Tunnel")


class EdgeTunnelClient:
    """Manages the persistent authenticated WebSocket tunnel to the Cloud Gateway."""

    def __init__(
        self,
        cloud_url: str,
        token: str,
        hub_id: Optional[str] = None,
        hub_name: Optional[str] = None,
        mock_mode: bool = False,
        telemetry_interval: int = 3,
        camera_enabled: bool = True,
        camera_source: Optional[Any] = None,
    ):
        self.cloud_url = cloud_url.rstrip("/")
        self.token = token
        self.hub_id = hub_id or config.get_edge_id()
        self.hub_name = hub_name or config.get_edge_name()
        self.interval = telemetry_interval
        self.hw = EdgeHardware(mock_mode=mock_mode)
        self.running = True
        self.db = EdgeDB()
        self.cameras: Dict[str, EdgeCamera] = {}

        # Initialize Camera & Face Recognition Subsystem
        cam_cfg = get_camera_config()
        self.camera_enabled = camera_enabled and cam_cfg.get("enabled", True)
        effective_source = camera_source if camera_source is not None else cam_cfg.get("source", 0)

        # Retrieve camera fleet from local SQLite
        db_cams = self.db.get_cameras()
        if not db_cams and self.camera_enabled:
            default_cam_dict = {
                "id": f"cam-{self.hub_id}-01",
                "hub_id": self.hub_id,
                "name": f"{self.hub_name} Main Camera",
                "room": "Entrance",
                "source": str(effective_source),
                "enabled": True,
                "face_detection": cam_cfg.get("face_detection", True),
                "recording": False,
            }
            self.db.save_camera(default_cam_dict)
            db_cams = [default_cam_dict]

        if self.camera_enabled:
            for c_info in db_cams:
                c_hub = c_info.get("hub_id", "")
                if c_hub and c_hub != self.hub_id:
                    continue
                if c_info.get("enabled", True):
                    cid = c_info.get("id", f"cam-{self.hub_id}-01")
                    c_src = c_info.get("source", effective_source)
                    cam_inst = EdgeCamera(
                        source=c_src,
                        width=cam_cfg.get("width", 640),
                        height=cam_cfg.get("height", 480),
                        face_detection=c_info.get("face_detection", True),
                        cooldown_seconds=cam_cfg.get("cooldown", 5.0),
                        hub_id=self.hub_id,
                        camera_id=cid,
                        db=self.db,
                    )
                    cam_inst.open()
                    self.cameras[cid] = cam_inst

        self.camera = self.cameras.get(f"cam-{self.hub_id}-01") or (next(iter(self.cameras.values())) if self.cameras else None)

        # Determine WebSocket URL
        ws_scheme = "wss" if self.cloud_url.startswith("https") else "ws"
        host_part = self.cloud_url.split("://")[-1]
        self.ws_url = f"{ws_scheme}://{host_part}/ws/edge?token={self.token}&hub_id={self.hub_id}&name={urllib.parse.quote(self.hub_name)}"

        # Initialize standard Raspberry Pi relay pins
        default_pins = [17, 27, 22, 23, 24, 25]
        for pin in default_pins:
            self.hw.setup_pin(pin, initial_state=False)

    def stop(self):
        """Signal client to stop and clean up hardware."""
        self.running = False
        self.hw.cleanup()
        for cam in self.cameras.values():
            cam.release()
        logger.info("Edge tunnel client stopped.")

    async def telemetry_loop(self, ws):
        """Continuously streams hardware metrics to the Cloud."""
        logger.info(f"Telemetry stream started (interval: {self.interval}s).")
        while self.running:
            try:
                metrics = self.hw.get_telemetry()
                metrics["hub_id"] = self.hub_id
                packet = {
                    "type": "telemetry",
                    "payload": metrics,
                }
                await ws.send(json.dumps(packet))
            except Exception as e:
                logger.warning(f"Telemetry send error: {e}")
                break
            await asyncio.sleep(self.interval)

    async def receive_loop(self, ws):
        """Processes incoming hardware instructions dispatched by the Cloud."""
        logger.info("Command receiver ready for cloud directives.")
        async for raw_msg in ws:
            try:
                msg = json.loads(raw_msg)
                msg_type = msg.get("type")
                payload = msg.get("payload", {})

                if msg_type == "execute_action":
                    await self._handle_execute_action(ws, payload)
                elif msg_type in ("sync_devices", "init_config"):
                    await self._handle_sync_devices(ws, payload)
                elif msg_type == "sync_cameras":
                    await self._handle_sync_cameras(ws, payload)
                elif msg_type == "sync_face_profiles":
                    await self._handle_sync_face_profiles(ws, payload)
                elif msg_type == "camera_snapshot":
                    await self._handle_camera_snapshot(ws, payload)
                elif msg_type == "camera_scan":
                    await self._handle_camera_scan(ws, payload)
                elif msg_type == "camera_config":
                    await self._handle_camera_config(ws, payload)
                elif msg_type == "sync_settings":
                    self._handle_sync_settings(payload)
                elif msg_type == "request_live_frame":
                    await self._handle_camera_snapshot(ws, payload)
                elif msg_type == "ping":
                    await ws.send(json.dumps({"type": "pong", "payload": {}}))
                else:
                    logger.debug(f"Received unhandled message type: {msg_type}")

            except json.JSONDecodeError:
                logger.error("Failed to parse incoming message JSON from cloud.")
            except Exception as e:
                logger.error(f"Error handling cloud message: {e}", exc_info=True)

    async def _handle_execute_action(self, ws, payload: Dict[str, Any]):
        """Executes hardware actuation dispatched from Cloud."""
        device_id = payload.get("device_id")
        pin = payload.get("gpio_pin")
        action = payload.get("action")
        state = payload.get("state", False)
        value = payload.get("value", 0)

        logger.info(f"[Actuation] Device '{device_id}' -> Action: {action}, GPIO: {pin}, State: {state}, Value: {value}")

        if pin is not None and int(pin) > 0:
            pin_num = int(pin)
            val_int = int(value) if value is not None else 0
            if val_int > 0 and val_int < 100 and state:
                self.hw.set_pwm(pin_num, val_int)
                msg_str = f"Hardware GPIO {pin_num} set to {val_int}% PWM"
            else:
                self.hw.write_pin(pin_num, bool(state), value=val_int)
                msg_str = f"Hardware GPIO {pin_num} switched {'ON' if state else 'OFF'}"

            # Send action result back to cloud
            result_packet = {
                "type": "action_result",
                "payload": {
                    "device_id": device_id,
                    "state": state,
                    "value": value,
                },
            }
            await ws.send(json.dumps(result_packet))

            # Emit activity event
            event_packet = {
                "type": "activity_event",
                "payload": {
                    "id": f"act-hw-{int(time.time()*1000)}",
                    "timestamp": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
                    "category": "hardware",
                    "message": msg_str,
                    "source": "edge-cli",
                },
            }
            await ws.send(json.dumps(event_packet))

    async def _handle_sync_devices(self, ws, payload: Any):
        """Synchronizes local GPIO states with Cloud device registry."""
        devices = []
        if isinstance(payload, list):
            devices = payload
        elif isinstance(payload, dict) and "devices" in payload:
            devices = payload["devices"]

        logger.info(f"Synchronizing {len(devices)} device states with local GPIO pins...")
        synced_count = 0
        for dev in devices:
            dev_hub = dev.get("hub_id")
            if dev_hub and dev_hub != self.hub_id:
                continue
            pin = dev.get("gpio_pin")
            state = dev.get("state", False)
            dev_type = str(dev.get("type", "")).lower()
            val = dev.get("value", 0)
            is_pwm = dev_type in ("dimmer", "fan")
            if pin and int(pin) > 0:
                pin_num = int(pin)
                self.hw.setup_pin(pin_num, initial_state=bool(state), is_pwm=is_pwm)
                if is_pwm and state and int(val) > 0:
                    self.hw.set_pwm(pin_num, int(val))
                synced_count += 1

        ack_packet = {
            "type": "activity_event",
            "payload": {
                "id": f"act-sync-{int(time.time()*1000)}",
                "timestamp": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
                "category": "system",
                "message": f"Edge hardware synchronized {synced_count} GPIO relay states.",
                "source": "edge-cli",
            },
        }
        await ws.send(json.dumps(ack_packet))

    async def _handle_camera_snapshot(self, ws, payload: Dict[str, Any]):
        """Capture on-demand snapshot and return to cloud."""
        target_cam = self.cameras.get(payload.get("camera_id")) or self.camera
        if not target_cam:
            return
        logger.info(f"Executing on-demand camera snapshot directive for '{target_cam.camera_id}'...")
        snap = target_cam.capture_snapshot(annotate=True, detect_faces=True)
        response_packet = {
            "type": "camera_snapshot",
            "payload": snap,
        }
        await ws.send(json.dumps(response_packet))

    async def _handle_camera_scan(self, ws, payload: Dict[str, Any]):
        """Execute biometric facial scan and return verification result."""
        target_cam = self.cameras.get(payload.get("camera_id")) or self.camera
        if not target_cam:
            return
        subject = payload.get("subject", "Authorized Tenant")
        logger.info(f"Executing biometric facial scan directive for '{subject}' on '{target_cam.camera_id}'...")
        res = target_cam.scan_biometric(subject_name=subject)
        response_packet = {
            "type": "camera_scan",
            "payload": res,
        }
        await ws.send(json.dumps(response_packet))

    async def _handle_camera_config(self, ws, payload: Dict[str, Any]):
        """Dynamically update camera source or detection options."""
        cid = payload.get("camera_id")
        target_cam = self.cameras.get(cid) or self.camera
        if not target_cam:
            return
        if "source" in payload:
            new_source = target_cam._parse_source(payload["source"])
            logger.info(f"Switching camera {target_cam.camera_id} source to: {new_source}")
            target_cam.source = new_source
            target_cam.release()
            target_cam.open()
        if "face_detection" in payload:
            target_cam.face_detection_enabled = bool(payload["face_detection"])
            logger.info(f"Face detection on {target_cam.camera_id} toggled to: {target_cam.face_detection_enabled}")

    async def _handle_sync_cameras(self, ws, payload: Any):
        """Synchronize multi-camera configuration with local SQLite database."""
        raw_list = payload if isinstance(payload, list) else []
        cams_list = [c for c in raw_list if not c.get("hub_id") or c.get("hub_id") == self.hub_id]
        self.db.sync_cameras(cams_list)
        logger.info(f"Synchronized {len(cams_list)} camera channel(s) with local SQLite.")

        cam_cfg = get_camera_config()
        active_ids = set()

        for c in cams_list:
            cid = c.get("id")
            if not cid:
                continue
            active_ids.add(cid)
            enabled = c.get("enabled", True)
            src = c.get("source", 0)

            if cid in self.cameras:
                if not enabled:
                    self.cameras[cid].release()
                    del self.cameras[cid]
                else:
                    self.cameras[cid].face_detection_enabled = c.get("face_detection", True)
            elif enabled:
                cam_inst = EdgeCamera(
                    source=src,
                    width=cam_cfg.get("width", 640),
                    height=cam_cfg.get("height", 480),
                    face_detection=c.get("face_detection", True),
                    cooldown_seconds=cam_cfg.get("cooldown", 5.0),
                    hub_id=self.hub_id,
                    camera_id=cid,
                    db=self.db,
                )
                cam_inst.open()
                self.cameras[cid] = cam_inst

        # Clean up deleted cameras
        for old_cid in list(self.cameras.keys()):
            if old_cid not in active_ids:
                self.cameras[old_cid].release()
                del self.cameras[old_cid]

        self.camera = self.cameras.get(f"cam-{self.hub_id}-01") or (next(iter(self.cameras.values())) if self.cameras else None)

    async def _handle_sync_face_profiles(self, ws, payload: Any):
        """Synchronize and train local face recognition model with enrolled profiles from cloud."""
        profiles = payload if isinstance(payload, list) else []
        self.db.sync_profiles(profiles)
        for cam in self.cameras.values():
            cam.sync_profiles(profiles)
        logger.info(f"Synchronized {len(profiles)} face profile(s) across {len(self.cameras)} edge camera(s).")

    def _handle_sync_settings(self, payload: Dict[str, Any]):
        """Update local camera recording and vision preferences from cloud settings."""
        for cam in self.cameras.values():
            if "edge_video_recording" in payload:
                cam.edge_video_recording = bool(payload["edge_video_recording"])
            if "recording_clip_seconds" in payload:
                cam.recording_clip_seconds = int(payload["recording_clip_seconds"])
            if "server_vision_enabled" in payload:
                cam.server_vision_enabled = bool(payload["server_vision_enabled"])

    async def _upload_recording_clip(self, clip_bytes: bytes, trigger_reason: str, recognized_name: str = "", duration: float = 8.0, camera_id: str = "cam-front-door"):
        """Uploads an encoded event MP4 video clip to cloud server."""
        if not clip_bytes:
            return
        try:
            upload_url = f"{self.cloud_url}/api/camera/recordings"
            query = urllib.parse.urlencode({
                "duration": str(duration),
                "trigger_reason": trigger_reason,
                "camera_id": camera_id,
                "recognized_name": recognized_name or "",
            })
            full_url = f"{upload_url}?{query}"
            req = urllib.request.Request(
                full_url,
                data=clip_bytes,
                headers={
                    "Authorization": f"Bearer {self.token}",
                    "Content-Type": "video/mp4",
                },
                method="POST",
            )
            loop = asyncio.get_event_loop()
            await loop.run_in_executor(None, urllib.request.urlopen, req)
            logger.info(f"[Video Recording] Uploaded {len(clip_bytes)} bytes event clip ({duration}s, {trigger_reason}, {camera_id}) to server.")
        except Exception as e:
            logger.warning(f"Failed to upload event recording clip: {e}")

    async def surveillance_loop(self, ws):
        """Monitors all active camera channels for face recognition events and dynamic event recording."""
        if not self.cameras:
            return
        logger.info(f"Multi-Camera surveillance active across {len(self.cameras)} channel(s).")
        while self.running:
            try:
                for cam_id, cam in list(self.cameras.items()):
                    ret, frame = cam.read_raw_frame()
                    if not ret or frame is None:
                        continue

                    # 1. Check for specific individual face recognition events
                    recog_events = cam.check_face_recognition_events()
                    for rec_event in recog_events:
                        logger.info(
                            f"[{cam_id}] Face Recognized: {rec_event['name']} ({rec_event['confidence']*100:.1f}%) "
                            f"-> Triggering Cloud Action: {rec_event.get('action_label', 'Actuation')}"
                        )
                        await ws.send(json.dumps({
                            "type": "face_recognized",
                            "payload": rec_event,
                        }))
                        await ws.send(json.dumps({
                            "type": "camera_snapshot",
                            "payload": {
                                "id": f"snap-rec-{int(time.time()*1000)}",
                                "timestamp": rec_event["timestamp"],
                                "data_url": rec_event["snapshot"],
                                "source": cam_id,
                                "camera_id": cam_id,
                                "width": cam.width,
                                "height": cam.height,
                                "face_detected": True,
                                "faces_count": 1,
                            },
                        }))

                    # 2. General presence detection
                    detected_faces = cam.detect_faces(frame) if cam.face_detection_enabled else []
                    human_present = len(recog_events) > 0 or len(detected_faces) > 0
                    subject = recog_events[0]["name"] if recog_events else ""
                    reason = "face_recognized" if recog_events else ("human_detected" if human_present else "none")

                    # Drive dynamic recording state machine
                    is_new_event, completed_clip = cam.process_recording_frame(frame, human_present, reason, subject)

                    if is_new_event and not recog_events:
                        logger.info(f"[{cam_id}] Visitor face spotted ({len(detected_faces)} face(s)).")
                        snap = cam.capture_snapshot(annotate=True, detect_faces=True)
                        if snap:
                            await ws.send(json.dumps({
                                "type": "camera_snapshot",
                                "payload": snap,
                            }))
                        await ws.send(json.dumps({
                            "type": "activity_event",
                            "payload": {
                                "id": f"act-face-{int(time.time()*1000)}",
                                "timestamp": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
                                "category": "security",
                                "message": f"Security: Visitor face detected on {cam_id}",
                                "source": "camera",
                            },
                        }))

                    if completed_clip:
                        await self._upload_recording_clip(
                            completed_clip["clip_bytes"],
                            completed_clip["trigger_reason"],
                            completed_clip["recognized_name"],
                            completed_clip["duration"],
                            camera_id=cam_id,
                        )

            except Exception as e:
                logger.debug(f"Surveillance loop check error: {e}")
            await asyncio.sleep(0.5)

    async def run(self):
        """Main connection management loop with exponential backoff."""
        logger.info(f"Connecting edge tunnel to: {self.cloud_url} (Hub ID: {self.hub_id})")
        backoff = 2

        while self.running:
            try:
                async with websockets.connect(self.ws_url) as ws:
                    logger.info("Connected to OmniHome Cloud WebSocket tunnel successfully!")
                    backoff = 2  # Reset backoff on successful connect

                    # Send edge_online handshake
                    handshake = {
                        "type": "edge_online",
                        "payload": {
                            "node": self.hub_name,
                            "name": self.hub_name,
                            "hub_id": self.hub_id,
                            "mock": self.hw.mock_mode,
                            "pins": list(self.hw.pins_state.keys()),
                            "camera": {
                                "enabled": self.camera_enabled,
                                "source": str(self.camera.source) if self.camera else "none",
                                "face_detection": self.camera.face_detection_enabled if self.camera else False,
                                "is_synthetic": self.camera.is_synthetic if self.camera else True,
                            },
                        },
                    }
                    await ws.send(json.dumps(handshake))

                    # Run telemetry, camera surveillance, and receiver concurrently
                    await asyncio.gather(
                        self.telemetry_loop(ws),
                        self.surveillance_loop(ws),
                        self.receive_loop(ws),
                    )

            except websockets.exceptions.InvalidStatusCode as e:
                if e.status_code == 401:
                    logger.error("Authentication failed: Invalid or expired JWT token. Please run 'omnihome-edge login'.")
                    return
                logger.warning(f"Connection rejected with status {e.status_code}. Retrying in {backoff}s...")
            except (ConnectionRefusedError, OSError) as e:
                logger.warning(f"Cloud connection refused ({e}). Retrying in {backoff}s...")
            except Exception as e:
                logger.error(f"WebSocket session dropped: {e}. Reconnecting in {backoff}s...")

            await asyncio.sleep(backoff)
            backoff = min(backoff * 2, 30)
