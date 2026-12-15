"""Run the server: python -m meshpilot"""
import os

from .app import app

app.run(
    host=os.environ.get("MESHPILOT_HOST", "127.0.0.1"),
    port=int(os.environ.get("MESHPILOT_PORT", "8080")),
    threaded=True,
)
