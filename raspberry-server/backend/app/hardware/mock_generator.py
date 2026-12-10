"""Centralized configurable mock sensor and hardware state generator."""

import math
import random
from typing import Optional

from app.schemas.sensor import SensorReadingInput


class MockDataGenerator:
    """Generates deterministic-friendly simulated readings for MOCK MODE only."""

    def __init__(
        self,
        scenario: str = "normal",
        seed: Optional[int] = None,
    ) -> None:
        self.scenario = scenario
        self._rng = random.Random(seed)
        self._step = 0
        self.disconnected_sensors: set[str] = set()

    def set_scenario(self, scenario: str) -> None:
        """Update the active simulation scenario."""
        self.scenario = scenario

    def disconnect_sensor(self, sensor_id: str) -> None:
        """Simulate an individual sensor disconnection."""
        self.disconnected_sensors.add(sensor_id)

    def reconnect_sensor(self, sensor_id: str) -> None:
        """Restore a simulated disconnected sensor."""
        self.disconnected_sensors.discard(sensor_id)

    def is_camera_available(self, camera_mock_available: bool = True) -> bool:
        """Determine simulated camera availability."""
        if self.scenario == "camera_offline":
            return False
        return camera_mock_available

    def generate_batch(self) -> Optional[list[SensorReadingInput]]:
        """Generate a batch of simulated readings, or None if simulating disconnect."""
        if self.scenario == "disconnect":
            return None

        self._step += 1
        wave = math.sin(self._step * 0.45)

        if self.scenario == "warning":
            temp_val = round(32.5 + wave * 1.5 + self._rng.uniform(-0.2, 0.2), 2)
            hum_val = round(79.0 + wave * 2.5 + self._rng.uniform(-0.3, 0.3), 2)
            gas_val = round(360.0 + abs(wave) * 40.0 + self._rng.uniform(-5.0, 5.0), 1)
            motion_val = 0.0
        elif self.scenario == "critical_gas":
            temp_val = round(26.0 + wave * 1.0, 2)
            hum_val = round(50.0 + wave * 2.0, 2)
            gas_val = round(740.0 + abs(wave) * 60.0 + self._rng.uniform(-5.0, 10.0), 1)
            motion_val = 0.0
        elif self.scenario == "motion":
            temp_val = round(22.5 + wave * 0.6, 2)
            hum_val = round(48.0 + wave * 1.5, 2)
            gas_val = round(140.0 + abs(wave) * 15.0, 1)
            motion_val = 1.0
        else:
            # normal or camera_offline
            temp_val = round(22.0 + wave * 1.2 + self._rng.uniform(-0.2, 0.2), 2)
            hum_val = round(47.0 + wave * 3.0 + self._rng.uniform(-0.5, 0.5), 2)
            gas_val = round(130.0 + abs(wave) * 20.0 + self._rng.uniform(-4.0, 4.0), 1)
            motion_val = 0.0

        hum_val = max(0.0, min(100.0, hum_val))
        gas_val = max(0.0, gas_val)

        candidates = [
            SensorReadingInput(
                sensor_id="temp-01",
                sensor_type="temperature",
                value=temp_val,
                unit="°C",
                device_id="arduino-main",
                raw_payload=f"mock:{self.scenario}",
            ),
            SensorReadingInput(
                sensor_id="hum-01",
                sensor_type="humidity",
                value=hum_val,
                unit="%",
                device_id="arduino-main",
                raw_payload=f"mock:{self.scenario}",
            ),
            SensorReadingInput(
                sensor_id="gas-01",
                sensor_type="gas",
                value=gas_val,
                unit="raw",
                device_id="arduino-main",
                raw_payload=f"mock:{self.scenario}",
            ),
            SensorReadingInput(
                sensor_id="motion-01",
                sensor_type="motion",
                value=motion_val,
                unit="detected",
                device_id="arduino-main",
                raw_payload=f"mock:{self.scenario}",
            ),
        ]

        return [
            reading
            for reading in candidates
            if reading.sensor_id not in self.disconnected_sensors
        ]
