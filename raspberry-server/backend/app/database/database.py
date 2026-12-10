"""SQLite database engine, session factory, and FastAPI dependency."""

from collections.abc import Generator
from pathlib import Path

from fastapi import Request
from sqlalchemy import Engine, create_engine, event
from sqlalchemy.engine.url import make_url
from sqlalchemy.orm import DeclarativeBase, Session, sessionmaker


class Base(DeclarativeBase):
    """Base declarative class for all SQLAlchemy ORM models."""


def _ensure_sqlite_directory(database_url: str) -> bool:
    """Create parent directory for file-backed SQLite databases.

    Returns True if the database is file-backed (not in-memory).
    """
    url = make_url(database_url)
    if not url.drivername.startswith("sqlite"):
        return False
    db_path = url.database
    if not db_path or db_path == ":memory:" or db_path.startswith("file::memory:"):
        return False
    Path(db_path).expanduser().resolve().parent.mkdir(parents=True, exist_ok=True)
    return True


def create_db_engine(database_url: str) -> Engine:
    """Create and configure a SQLAlchemy engine with SQLite safety PRAGMAs."""
    is_sqlite = database_url.startswith("sqlite")
    is_file_sqlite = _ensure_sqlite_directory(database_url) if is_sqlite else False

    connect_args = {"check_same_thread": False} if is_sqlite else {}
    engine = create_engine(
        database_url,
        connect_args=connect_args,
        future=True,
    )

    if is_sqlite:

        @event.listens_for(engine, "connect")
        def _set_sqlite_pragmas(dbapi_connection, _connection_record) -> None:
            cursor = dbapi_connection.cursor()
            cursor.execute("PRAGMA foreign_keys=ON;")
            cursor.execute("PRAGMA busy_timeout=5000;")
            if is_file_sqlite:
                cursor.execute("PRAGMA journal_mode=WAL;")
                cursor.execute("PRAGMA synchronous=NORMAL;")
            cursor.close()

    return engine


def create_session_factory(engine: Engine) -> sessionmaker[Session]:
    """Create a configured sessionmaker bound to the provided engine."""
    return sessionmaker(
        bind=engine,
        autocommit=False,
        autoflush=False,
        expire_on_commit=False,
    )


def init_db(engine: Engine) -> None:
    """Initialize all database tables."""
    # Import models so metadata is populated before create_all.
    import app.database.models  # noqa: F401

    Base.metadata.create_all(bind=engine)


def get_db(request: Request) -> Generator[Session, None, None]:
    """Yield a scoped SQLAlchemy session bound to the current app instance."""
    session_factory: sessionmaker[Session] = request.app.state.session_factory
    db = session_factory()
    try:
        yield db
    finally:
        db.close()
