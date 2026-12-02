FROM python:3.10-slim

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    PIP_NO_CACHE_DIR=1 \
    HOME=/tmp \
    MPLCONFIGDIR=/tmp/matplotlib

WORKDIR /app

# System dependencies required for PostgreSQL client libraries
RUN apt-get update && apt-get install -y --no-install-recommends \
    libpq-dev \
    gcc \
    && rm -rf /var/lib/apt/lists/*

# Install Python dependencies
COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt gunicorn

# Copy the application
COPY . .

# Run as an unprivileged user
RUN useradd --create-home --uid 10001 appuser \
    && mkdir -p /app/instance /app/persistent_storage \
    && chown -R appuser:appuser /app

USER appuser

EXPOSE 5000

# Run migrations and start the application
CMD ["sh", "-c", "flask db upgrade && gunicorn -b 0.0.0.0:5000 --workers 2 --timeout 60 --access-logfile - 'app:create_app()'"]
