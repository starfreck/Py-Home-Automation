"""OmniHome Edge Hardware Abstraction Layer.

Manages GPIO channels on physical Raspberry Pi (3/4/5) and handles automatic
virtual emulation on non-Pi or development platforms. Collects CPU telemetry,
temperatures, memory, and wattage estimates.
"""

import logging
import os
import time
from typing import Any, Dict, List, Optional, Tuple

try:
    import psutil
except ImportError:
    psutil = None

# Detect physical Raspberry Pi GPIO capability
HAS_RPI_GPIO = False
try:
    import RPi.GPIO as GPIO  # type: ignore
    GPIO.setmode(GPIO.BCM)
    GPIO.setwarnings(False)
    HAS_RPI_GPIO = True
except (ImportError, RuntimeError):
    HAS_RPI_GPIO = False

logger = logging.getLogger("OmniHomeEdge.Hardware")


class EdgeHardware:
    """Hardware controller for GPIO actuation and sensor telemetry."""

    def __init__(self, mock_mode: bool = False):
        self.mock_mode = mock_mode or (not HAS_RPI_GPIO)
        self.pins_state: Dict[int, bool] = {}
        self.pins_value: Dict[int, int] = {}
        self.pins_pwm: Dict[int, Any] = {}

        if self.mock_mode:
            logger.info("Initializing in VIRTUAL HARDWARE EMULATION mode (No physical GPIO).")
        else:
            logger.info("Physical RPi.GPIO hardware detected and active.")

    def setup_pin(self, pin: int, initial_state: bool = False, is_pwm: bool = False):
        """Configure a pin as output or PWM with initial state."""
        self.pins_state[pin] = initial_state
        self.pins_value[pin] = 100 if initial_state else 0
        if not self.mock_mode and HAS_RPI_GPIO:
            try:
                GPIO.setup(pin, GPIO.OUT)
                if is_pwm:
                    pwm = GPIO.PWM(pin, 100)
                    pwm.start(100 if initial_state else 0)
                    self.pins_pwm[pin] = pwm
                else:
                    GPIO.output(pin, GPIO.HIGH if initial_state else GPIO.LOW)
            except Exception as e:
                logger.error(f"Failed to setup physical GPIO pin {pin}: {e}")
        logger.info(f"GPIO Pin {pin} configured -> State: {'HIGH/ON' if initial_state else 'LOW/OFF'} (PWM: {is_pwm})")

    def set_pwm(self, pin: int, value: int) -> bool:
        """Set PWM duty cycle (0-100%) on a pin for dimmers or variable-speed fans."""
        clamped_val = max(0, min(100, int(value)))
        self.pins_value[pin] = clamped_val
        self.pins_state[pin] = (clamped_val > 0)

        if not self.mock_mode and HAS_RPI_GPIO:
            try:
                if pin not in self.pins_pwm:
                    GPIO.setup(pin, GPIO.OUT)
                    pwm = GPIO.PWM(pin, 100)
                    pwm.start(clamped_val)
                    self.pins_pwm[pin] = pwm
                else:
                    self.pins_pwm[pin].ChangeDutyCycle(clamped_val)
            except Exception as e:
                logger.error(f"Error updating PWM on GPIO {pin}: {e}")
                return False

        logger.info(f"Actuated GPIO {pin} PWM -> {clamped_val}%")
        return True

    def write_pin(self, pin: int, state: bool, value: Optional[int] = None) -> bool:
        """Set state of a pin (HIGH / LOW) or PWM duty cycle if value specified."""
        self.pins_state[pin] = state
        if value is not None:
            self.pins_value[pin] = max(0, min(100, int(value)))

        if not self.mock_mode and HAS_RPI_GPIO:
            try:
                if pin in self.pins_pwm:
                    duty = value if (value is not None and state) else (100 if state else 0)
                    self.pins_pwm[pin].ChangeDutyCycle(duty)
                else:
                    GPIO.output(pin, GPIO.HIGH if state else GPIO.LOW)
            except Exception as e:
                logger.error(f"Error actuating physical GPIO {pin}: {e}")
                return False
        logger.info(f"Actuated GPIO {pin} -> {'ON (HIGH)' if state else 'OFF (LOW)'} (Value: {self.pins_value.get(pin, 0)})")
        return True

    def get_pin(self, pin: int) -> bool:
        """Get current state of a pin."""
        return self.pins_state.get(pin, False)

    def get_pin_value(self, pin: int) -> int:
        """Get current PWM value of a pin (0-100)."""
        return self.pins_value.get(pin, 100 if self.pins_state.get(pin, False) else 0)

    def read_cpu_temp(self) -> float:
        """Read Raspberry Pi SoC temperature from thermal zone or psutil."""
        thermal_path = "/sys/class/thermal/thermal_zone0/temp"
        if os.path.exists(thermal_path):
            try:
                with open(thermal_path, "r", encoding="utf-8") as f:
                    return round(float(f.read().strip()) / 1000.0, 1)
            except Exception:
                pass

        if psutil and hasattr(psutil, "sensors_temperatures"):
            try:
                temps = psutil.sensors_temperatures()
                if temps:
                    for _, entries in temps.items():
                        if entries:
                            return round(entries[0].current, 1)
            except Exception:
                pass
        return 38.5

    def read_ambient_sensors(self) -> Tuple[float, float]:
        """Read room ambient temperature and humidity from IIO/hwmon, env, or fallback."""
        temp = None
        hum = None

        if "OMNIHOME_AMB_TEMP" in os.environ:
            try:
                temp = float(os.environ["OMNIHOME_AMB_TEMP"])
            except ValueError:
                pass
        if "OMNIHOME_AMB_HUMIDITY" in os.environ:
            try:
                hum = float(os.environ["OMNIHOME_AMB_HUMIDITY"])
            except ValueError:
                pass

        if temp is None or hum is None:
            try:
                import glob
                for path in glob.glob("/sys/bus/iio/devices/iio:device*"):
                    t_file = os.path.join(path, "in_temp_input")
                    h_file = os.path.join(path, "in_humidityrelative_input")
                    if temp is None and os.path.exists(t_file):
                        with open(t_file, "r", encoding="utf-8") as f:
                            raw = float(f.read().strip())
                            temp = round(raw / 1000.0 if raw > 100 else raw, 1)
                    if hum is None and os.path.exists(h_file):
                        with open(h_file, "r", encoding="utf-8") as f:
                            raw = float(f.read().strip())
                            hum = round(raw / 1000.0 if raw > 100 else raw, 1)
            except Exception:
                pass

        return (
            temp if temp is not None else 22.5,
            hum if hum is not None else 48.0,
        )

    def get_telemetry(self) -> Dict[str, Any]:
        """Aggregate live hardware telemetry for cloud ingestion."""
        cpu_usage = psutil.cpu_percent(interval=0.05) if psutil else 4.2
        mem_usage = psutil.virtual_memory().percent if psutil else 23.5
        cpu_temp = self.read_cpu_temp()
        amb_temp, amb_humidity = self.read_ambient_sensors()
        active_relays = sum(1 for s in self.pins_state.values() if s)

        # Baseline edge idle draw is ~12W + ~45W per active physical relay
        watts = round(active_relays * 45.0 + 12.0, 1)

        return {
            "temperature": amb_temp,
            "humidity": amb_humidity,
            "total_watts": watts,
            "cpu_usage": round(cpu_usage, 1),
            "memory_usage": round(mem_usage, 1),
            "cpu_temp": round(cpu_temp, 1),
            "active_count": active_relays,
            "total_count": len(self.pins_state) if self.pins_state else 6,
            "timestamp": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        }

    def cleanup(self):
        """Reset physical GPIO and PWM pins on shutdown."""
        for p, pwm in self.pins_pwm.items():
            try:
                pwm.stop()
            except Exception:
                pass
        self.pins_pwm.clear()

        if not self.mock_mode and HAS_RPI_GPIO:
            try:
                GPIO.cleanup()
                logger.info("Physical GPIO pins successfully reset and cleaned up.")
            except Exception as e:
                logger.error(f"GPIO cleanup error: {e}")
