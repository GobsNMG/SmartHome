"""WebSocket connection manager for real-time event broadcasting."""

import asyncio
from datetime import datetime, timezone
import logging
from typing import Any

from fastapi import WebSocket

logger = logging.getLogger(__name__)


class ConnectionManager:
    """Manages active WebSocket clients and broadcasts real-time domain events."""

    def __init__(self) -> None:
        self._connections: dict[WebSocket, str] = {}
        self._lock = asyncio.Lock()

    @property
    def active_count(self) -> int:
        """Return the number of currently tracked connections."""
        return len(self._connections)

    async def connect(self, websocket: WebSocket, username: str) -> None:
        """Accept a WebSocket connection and register the authenticated user."""
        await websocket.accept()
        async with self._lock:
            self._connections[websocket] = username
        logger.info("WebSocket connected: user=%s active=%d", username, len(self._connections))

    async def disconnect(self, websocket: WebSocket) -> None:
        """Remove a WebSocket connection from the active pool."""
        async with self._lock:
            username = self._connections.pop(websocket, None)
        if username is not None:
            logger.info(
                "WebSocket disconnected: user=%s active=%d",
                username,
                len(self._connections),
            )

    @staticmethod
    def build_message(event: str, data: dict[str, Any]) -> dict[str, Any]:
        """Construct a standardized UTC WebSocket event envelope."""
        return {
            "event": event,
            "timestamp": datetime.now(timezone.utc).isoformat(),
            "data": data,
        }

    async def send_personal(
        self, websocket: WebSocket, event: str, data: dict[str, Any]
    ) -> bool:
        """Send an event payload to a single WebSocket client."""
        payload = self.build_message(event, data)
        try:
            await websocket.send_json(payload)
            return True
        except Exception as exc:
            logger.debug("WebSocket send failed, disconnecting client: %s", exc)
            await self.disconnect(websocket)
            return False

    async def broadcast(self, event: str, data: dict[str, Any]) -> int:
        """Broadcast an event to all connected clients, cleaning up dead sockets."""
        async with self._lock:
            targets = list(self._connections.keys())

        if not targets:
            return 0

        payload = self.build_message(event, data)
        sent = 0
        dead: list[WebSocket] = []

        for ws in targets:
            try:
                await ws.send_json(payload)
                sent += 1
            except Exception as exc:
                logger.debug("Dropping dead WebSocket during broadcast: %s", exc)
                dead.append(ws)

        if dead:
            async with self._lock:
                for ws in dead:
                    self._connections.pop(ws, None)

        return sent

    async def close_all(self, code: int = 1001, reason: str = "Server shutting down") -> None:
        """Gracefully close all active WebSocket connections."""
        async with self._lock:
            targets = list(self._connections.keys())
            self._connections.clear()

        for ws in targets:
            try:
                await ws.close(code=code, reason=reason)
            except Exception:
                pass
