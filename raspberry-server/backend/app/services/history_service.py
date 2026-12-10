"""Historical sensor reading queries and data retention helpers."""

from datetime import datetime, timedelta
from typing import Optional

from sqlalchemy import asc, desc, func
from sqlalchemy.orm import Session

from app.database.models import SensorReading, utc_now


class HistoryService:
    """Queries and prunes time-series sensor readings in SQLite."""

    def query_history(
        self,
        db: Session,
        *,
        sensor_id: Optional[str] = None,
        sensor_type: Optional[str] = None,
        start_time: Optional[datetime] = None,
        end_time: Optional[datetime] = None,
        limit: int = 100,
        offset: int = 0,
        order: str = "desc",
    ) -> dict:
        """Query historical sensor readings with filtering, pagination, and SQL stats."""
        filters = []
        if sensor_id is not None:
            filters.append(SensorReading.sensor_id == sensor_id)
        if sensor_type is not None:
            filters.append(SensorReading.sensor_type == sensor_type)
        if start_time is not None:
            filters.append(SensorReading.recorded_at >= start_time)
        if end_time is not None:
            filters.append(SensorReading.recorded_at <= end_time)

        base_query = db.query(SensorReading).filter(*filters)
        total = base_query.count()

        order_clause = (
            asc(SensorReading.recorded_at)
            if order.lower() == "asc"
            else desc(SensorReading.recorded_at)
        )
        items = (
            base_query.order_by(order_clause, desc(SensorReading.id))
            .offset(offset)
            .limit(limit)
            .all()
        )

        stats_row = (
            db.query(
                func.count(SensorReading.id),
                func.min(SensorReading.value),
                func.max(SensorReading.value),
                func.avg(SensorReading.value),
            )
            .filter(*filters)
            .one()
        )

        return {
            "items": items,
            "total": total,
            "limit": limit,
            "offset": offset,
            "stats": {
                "count": int(stats_row[0] or 0),
                "min_value": float(stats_row[1]) if stats_row[1] is not None else None,
                "max_value": float(stats_row[2]) if stats_row[2] is not None else None,
                "avg_value": round(float(stats_row[3]), 4)
                if stats_row[3] is not None
                else None,
            },
        }

    def prune_old_readings(self, db: Session, retention_days: int) -> int:
        """Delete historical readings older than retention_days."""
        cutoff = utc_now() - timedelta(days=retention_days)
        deleted = (
            db.query(SensorReading)
            .filter(SensorReading.recorded_at < cutoff)
            .delete(synchronize_session=False)
        )
        db.commit()
        return int(deleted)
