"""Sentence vectors from the multilingual model installed with the recipe.

The model is loaded from its folder in /opt/aggregator/models, never
downloaded, on first use, and let go after a few idle minutes so a quiet
server holds little memory. Vectors are unit length: a dot product is the
cosine similarity.
"""

import ctypes
import gc
import threading
import time

import numpy as np

from . import config

MODEL_NAME = "sentence-transformers/paraphrase-multilingual-MiniLM-L12-v2"
DIMENSIONS = 384


def to_blob(vector: np.ndarray) -> bytes:
    return np.asarray(vector, dtype=np.float32).tobytes()


def from_blob(blob: bytes | None) -> np.ndarray | None:
    return None if blob is None else np.frombuffer(blob, dtype=np.float32)


def normalize(matrix: np.ndarray) -> np.ndarray:
    norms = np.linalg.norm(matrix, axis=-1, keepdims=True)
    return matrix / np.where(norms == 0, 1, norms)


class Embedder:
    def __init__(self, threads: int = 2, idle_after: float = 300.0):
        self.threads, self.idle_after = threads, idle_after
        self._model = None
        self._used = 0.0
        self._lock = threading.Lock()

    def vectors(self, texts: list[str]) -> np.ndarray:
        """One unit vector per text, as a (len(texts), 384) float32 array."""
        if not texts:
            return np.zeros((0, DIMENSIONS), dtype=np.float32)
        with self._lock:
            if self._model is None:
                from fastembed import TextEmbedding
                self._model = TextEmbedding(model_name=MODEL_NAME, specific_model_path=str(config.EMBED_MODEL),
                                            threads=self.threads, lazy_load=False)
            matrix = np.array(list(self._model.embed(texts, batch_size=8)), dtype=np.float32)
            self._used = time.monotonic()
        return normalize(matrix)

    def vector(self, text: str) -> np.ndarray:
        return self.vectors([text])[0]

    def release_if_idle(self) -> None:
        with self._lock:
            if self._model is not None and time.monotonic() - self._used > self.idle_after:
                self._model = None
                return_memory()


def return_memory() -> None:
    """Hands freed memory back to the system: without it a released model
    keeps the process at several hundred megabytes."""
    gc.collect()
    try:
        ctypes.CDLL("libc.so.6").malloc_trim(0)
    except (OSError, AttributeError):
        pass
