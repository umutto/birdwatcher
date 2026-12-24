# syntax=docker/dockerfile:1

FROM python:3.14-slim-trixie

ENV UV_LINK_MODE=copy

WORKDIR /app

# Create non-root user early so this layer stays cached across builds
RUN groupadd -r appgroup && useradd -r -g appgroup appuser

# Copy only dependency manifests so source edits do not invalidate the venv layer
COPY gen/python/pyproject.toml /app/gen/python/pyproject.toml
COPY services/vision/pyproject.toml services/vision/uv.lock services/vision/README.md /app/services/vision/

# Install third-party dependencies with uv mounted ephemerally (excluded from final image)
RUN --mount=from=ghcr.io/astral-sh/uv:latest,source=/uv,target=/bin/uv \
    cd /app/services/vision && \
    uv sync --frozen --no-dev --no-install-local --no-cache

# Copy generated protobufs and application source in small, fast layers
COPY gen/python/birdwatcher /app/gen/python/birdwatcher
COPY services/vision/src /app/services/vision/src

ENV PATH="/app/services/vision/.venv/bin:$PATH"
ENV PYTHONPATH="/app/gen/python:/app/services/vision/src"

USER appuser

ENTRYPOINT ["python", "-m", "vision"]
