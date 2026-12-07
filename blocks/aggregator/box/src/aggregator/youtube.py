"""YouTube: a channel or playlist as a feed, and a video as text.

A transcript comes from the video's captions (made by its author, or
YouTube's automatic ones) when there are any. Only when there are none is
the audio downloaded and transcribed on this machine's CPU with Whisper,
for videos up to MAX_AUDIO_MINUTES long; the audio is deleted afterwards.
"""

import re
import shutil
import threading
import urllib.parse

from . import config
from .embed import return_memory

ID = re.compile(r"^[A-Za-z0-9_-]{11}$")


def video_id(url: str) -> str | None:
    """The video's id from any common form of its address."""
    if ID.match(url):
        return url
    parts = urllib.parse.urlsplit(url)
    host = (parts.hostname or "").lower().removeprefix("www.").removeprefix("m.")
    if host == "youtu.be":
        candidate = parts.path.strip("/").split("/")[0]
    elif host in ("youtube.com", "music.youtube.com", "youtube-nocookie.com"):
        query = urllib.parse.parse_qs(parts.query)
        if "v" in query:
            candidate = query["v"][0]
        else:
            segments = [s for s in parts.path.split("/") if s]
            candidate = segments[1] if len(segments) >= 2 and segments[0] in ("shorts", "embed", "live", "v") else ""
    else:
        return None
    return candidate if ID.match(candidate) else None


def feed_url(url: str) -> str | None:
    """YouTube's own RSS feed for a playlist or a channel address that
    carries its id; None for other addresses (a handle such as /@name is
    left to Miniflux's discovery, which reads the channel page)."""
    parts = urllib.parse.urlsplit(url)
    host = (parts.hostname or "").lower().removeprefix("www.").removeprefix("m.")
    if host != "youtube.com":
        return None
    query = urllib.parse.parse_qs(parts.query)
    if "list" in query and parts.path in ("/playlist", "/watch"):
        return "https://www.youtube.com/feeds/videos.xml?playlist_id=" + query["list"][0]
    match = re.match(r"^/channel/(UC[A-Za-z0-9_-]{22})", parts.path)
    if match:
        return "https://www.youtube.com/feeds/videos.xml?channel_id=" + match.group(1)
    return None


def timed_paragraphs(pieces: list[tuple[float, str]], every: float = 60.0) -> str:
    """Caption pieces (start in seconds, text) as paragraphs of about a
    minute each, each opening with its time, so a passage can be cited."""
    paragraphs, current, opened = [], [], None
    for start, text in pieces:
        text = " ".join(text.split())
        if not text:
            continue
        if opened is None or start - opened >= every:
            if current:
                paragraphs.append(" ".join(current))
            opened, current = start, [f"[{int(start) // 60}:{int(start) % 60:02d}]"]
        current.append(text)
    if current:
        paragraphs.append(" ".join(current))
    return "\n\n".join(paragraphs)


class TranscriptError(Exception):
    """No transcript could be made; the message says why."""


_whisper_lock = threading.Lock()


def metadata(url: str) -> dict:
    """Title, channel and duration, through yt-dlp (empty when YouTube refuses)."""
    import yt_dlp
    options = {"quiet": True, "no_warnings": True, "skip_download": True, "noplaylist": True,
               "js_runtimes": {"node": {}}}
    try:
        with yt_dlp.YoutubeDL(options) as ydl:
            info = ydl.extract_info(url, download=False)
        return {"title": info.get("title") or "", "channel": info.get("channel") or info.get("uploader") or "",
                "duration": info.get("duration") or 0, "language": info.get("language") or ""}
    except yt_dlp.utils.DownloadError as err:
        return {"error": str(err).removeprefix("ERROR: ")}


def captions(video: str, language: str | None) -> tuple[str, str] | None:
    """The captions' text and a note of which; None when the video has none."""
    from youtube_transcript_api import (CouldNotRetrieveTranscript, NoTranscriptFound, TranscriptsDisabled,
                                        YouTubeTranscriptApi)
    try:
        listing = YouTubeTranscriptApi().list(video)
    except (TranscriptsDisabled, NoTranscriptFound):
        return None
    except CouldNotRetrieveTranscript as err:
        raise TranscriptError(f"YouTube did not give the captions: {str(err).splitlines()[0] if str(err) else type(err).__name__}") from err
    available = list(listing)
    if not available:
        return None
    chosen = None
    if language:
        chosen = next((t for t in available if t.language_code.split("-")[0] == language and not t.is_generated), None) \
            or next((t for t in available if t.language_code.split("-")[0] == language), None)
    # Otherwise the author's own captions, then YouTube's automatic ones,
    # which are in the language spoken.
    chosen = chosen or next((t for t in available if not t.is_generated), None) or available[0]
    try:
        fetched = chosen.fetch()
    except CouldNotRetrieveTranscript as err:
        raise TranscriptError(f"YouTube did not give the captions: {type(err).__name__}") from err
    kind = "automatic captions" if chosen.is_generated else "captions"
    text = timed_paragraphs([(snippet.start, snippet.text) for snippet in fetched.snippets])
    return text, f"{kind}, {chosen.language_code}"


def whisper(url: str, language: str | None, duration: float) -> tuple[str, str]:
    """Downloads the audio and transcribes it on the CPU."""
    import yt_dlp
    from faster_whisper import WhisperModel
    if not duration:
        raise TranscriptError("the video has no captions, and its length is unknown, so it was not transcribed")
    current = config.settings()
    if duration > current.audio_max_minutes * 60:
        raise TranscriptError(f"the video has no captions and is {int(duration // 60)} minutes long; "
                              f"transcribing here is limited to {current.audio_max_minutes} minutes "
                              "(the setting audio_max_minutes)")
    folder = config.AUDIO_DIR
    folder.mkdir(parents=True, exist_ok=True)
    options = {"quiet": True, "no_warnings": True, "noprogress": True, "noplaylist": True, "format": "bestaudio[abr<=160]/bestaudio/best",
               "outtmpl": str(folder / "%(id)s.%(ext)s"), "js_runtimes": {"node": {}}}
    with _whisper_lock:
        try:
            with yt_dlp.YoutubeDL(options) as ydl:
                info = ydl.extract_info(url, download=True)
                path = info["requested_downloads"][0]["filepath"]
            model = WhisperModel(str(config.WHISPER_MODEL), device="cpu", compute_type="int8",
                                 cpu_threads=current.whisper_threads)
            segments, info = model.transcribe(path, language=language, vad_filter=True, beam_size=1)
            text = timed_paragraphs([(segment.start, segment.text) for segment in segments])
        except yt_dlp.utils.DownloadError as err:
            raise TranscriptError(f"the audio could not be downloaded: {str(err).removeprefix('ERROR: ')}") from err
        finally:
            shutil.rmtree(folder, ignore_errors=True)
            model = None
            return_memory()
    return text, f"transcribed here with Whisper, {info.language}"


def transcript(url: str, language: str | None) -> tuple[str, str]:
    """(header, text) for a video: captions first, Whisper when there are none."""
    video = video_id(url)
    if not video:
        raise TranscriptError(f"{url} is not a YouTube video address")
    watch = f"https://www.youtube.com/watch?v={video}"
    meta = metadata(watch)
    found = captions(video, language)
    if found is None:
        if "error" in meta:
            raise TranscriptError(f"the video has no captions, and YouTube refused the download: {meta['error']}")
        spoken = (language or meta.get("language") or "").split("-")[0] or None
        found = whisper(watch, spoken, meta.get("duration") or 0)
    text, how = found
    title = meta.get("title") or watch
    details = [meta.get("channel") or "", f"{int(meta['duration']) // 60} min" if meta.get("duration") else "", how]
    header = f"{title}\n{watch} · " + " · ".join(d for d in details if d)
    return header, text
