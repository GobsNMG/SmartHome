"""Authentication endpoints for mobile clients and Swagger UI."""

from fastapi import APIRouter, Depends, HTTPException, status
from fastapi.security import OAuth2PasswordRequestForm
from sqlalchemy.orm import Session

from app.core.config import Settings
from app.core.security import (
    create_access_token,
    get_app_settings,
    get_current_user,
    hash_password,
    verify_password,
)
from app.database.database import get_db
from app.database.models import SystemEvent, User, utc_now
from app.schemas.system import (
    ChangePasswordRequest,
    LoginRequest,
    TokenResponse,
    UserResponse,
)

router = APIRouter(prefix="/api/auth", tags=["Authentication"])


def _authenticate_user(db: Session, username: str, password: str) -> User:
    user = db.query(User).filter(User.username == username).first()
    if user is None or not user.is_active or not verify_password(password, user.password_hash):
        raise HTTPException(
            status_code=status.HTTP_401_UNAUTHORIZED,
            detail="Invalid username or password.",
            headers={"WWW-Authenticate": "Bearer"},
        )
    user.last_login_at = utc_now()
    db.add(
        SystemEvent(
            event_type="auth_login",
            severity="INFO",
            message=f"User '{user.username}' authenticated.",
            actor=user.username,
        )
    )
    db.commit()
    db.refresh(user)
    return user


@router.post("/login", response_model=TokenResponse)
def login(
    payload: LoginRequest,
    db: Session = Depends(get_db),
    settings: Settings = Depends(get_app_settings),
) -> TokenResponse:
    """Authenticate with JSON credentials and receive a JWT access token."""
    user = _authenticate_user(db, payload.username, payload.password)
    token = create_access_token(
        {"sub": user.username, "role": user.role},
        settings=settings,
    )
    return TokenResponse(
        access_token=token,
        expires_in_minutes=settings.ACCESS_TOKEN_EXPIRE_MINUTES,
        username=user.username,
        role=user.role,
    )


@router.post("/token", response_model=TokenResponse, include_in_schema=True)
def login_oauth2_form(
    form_data: OAuth2PasswordRequestForm = Depends(),
    db: Session = Depends(get_db),
    settings: Settings = Depends(get_app_settings),
) -> TokenResponse:
    """OAuth2 password flow endpoint for Swagger UI authorization."""
    user = _authenticate_user(db, form_data.username, form_data.password)
    token = create_access_token(
        {"sub": user.username, "role": user.role},
        settings=settings,
    )
    return TokenResponse(
        access_token=token,
        expires_in_minutes=settings.ACCESS_TOKEN_EXPIRE_MINUTES,
        username=user.username,
        role=user.role,
    )


@router.get("/me", response_model=UserResponse)
def read_current_user(current_user: User = Depends(get_current_user)) -> UserResponse:
    """Return the profile of the currently authenticated user."""
    return UserResponse.model_validate(current_user)


@router.post("/change-password")
def change_password(
    payload: ChangePasswordRequest,
    current_user: User = Depends(get_current_user),
    db: Session = Depends(get_db),
) -> dict[str, str]:
    """Rotate password for the authenticated user."""
    if not verify_password(payload.current_password, current_user.password_hash):
        raise HTTPException(
            status_code=status.HTTP_400_BAD_REQUEST,
            detail="Current password is incorrect.",
        )

    current_user.password_hash = hash_password(payload.new_password)
    db.add(
        SystemEvent(
            event_type="auth_password_changed",
            severity="INFO",
            message=f"User '{current_user.username}' changed password.",
            actor=current_user.username,
        )
    )
    db.commit()
    return {"status": "ok", "message": "Password updated successfully."}
