#!/usr/bin/env python3
"""Onzoku beets tagging helper CLI.

Reads a JSON payload from stdin and writes a JSON response to stdout.
All diagnostic output goes to stderr so stdout always contains clean JSON.

Commands:
    identify - Read current tags and query beets autotagger for match candidates.
    apply    - Write tags via mediafile, optionally embed cover art and organize files.
"""

from __future__ import annotations

import contextlib
import json
import os
import re
import shutil
import sys
import traceback
from typing import Any

MAX_COVER_ART_BYTES = 10 * 1024 * 1024  # 10 MB
COVER_ART_TIMEOUT_SECONDS = 10
MAX_COVER_REDIRECTS = 5
DEFAULT_PATH_TEMPLATE = "$albumartist/$album ($year)/$track - $title"
DEFAULT_SINGLETON_TEMPLATE = "$artist/$title"
ARTIST_SEPARATOR = "; "

_UUID_RE = re.compile(
    r"^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$"
)

# Explicit multi-artist join tokens that are safe to split when only a combined
# string is available (never split on '&', ',', or '/' because single artists
# like "Simon & Garfunkel", "Earth, Wind & Fire", or "AC/DC" contain them).
_ARTIST_SPLIT_RE = re.compile(
    r"(?:\s*;\s*|\s+(?:feat\.|ft\.|featuring|×)\s+)",
    re.IGNORECASE,
)


def _is_trusted_cover_host(host: str) -> bool:
    host = (host or "").strip().lower().rstrip(".")
    if not host:
        return False
    if host in ("coverartarchive.org", "archive.org"):
        return True
    if host.endswith(".archive.org") and len(host) > len(".archive.org"):
        return True
    return False


def _is_trusted_cover_url(raw_url: str) -> bool:
    from urllib.parse import urlparse

    parsed = urlparse(raw_url)
    if parsed.scheme.lower() != "https":
        return False
    if parsed.username is not None or parsed.password is not None:
        return False
    if parsed.port is not None and parsed.port != 443:
        return False
    return _is_trusted_cover_host(parsed.hostname or "")


def _int_or_zero(val: Any) -> int:
    if val is None or val == "":
        return 0
    try:
        return int(val)
    except (TypeError, ValueError):
        return 0


def _str_or_empty(val: Any) -> str:
    if val is None:
        return ""
    return str(val).strip()


def _split_artist_string(value: Any) -> list[str]:
    text = _str_or_empty(value)
    if not text:
        return []
    parts: list[str] = []
    seen: set[str] = set()
    for part in _ARTIST_SPLIT_RE.split(text):
        cleaned = part.strip()
        if not cleaned:
            continue
        key = cleaned.casefold()
        if key in seen:
            continue
        seen.add(key)
        parts.append(cleaned)
    return parts


def _normalize_artists(raw_list: Any, fallback_str: Any = "") -> list[str]:
    out: list[str] = []
    seen: set[str] = set()

    if isinstance(raw_list, (list, tuple)):
        for entry in raw_list:
            for name in _split_artist_string(entry):
                key = name.casefold()
                if key in seen:
                    continue
                seen.add(key)
                out.append(name)

    if out:
        return out

    return _split_artist_string(fallback_str)


def _join_artists(artists: list[str]) -> str:
    return ARTIST_SEPARATOR.join(artists)


def _extract_info_artists(info: Any) -> list[str]:
    if info is None:
        return []
    for attr in ("artists", "artists_credit"):
        vals = _normalize_artists(getattr(info, attr, None))
        if vals:
            return vals
    for attr in ("artist", "artist_credit"):
        vals = _split_artist_string(getattr(info, attr, ""))
        if vals:
            return vals
    return []


def _read_mediafile_artists(mf: Any, list_attr: str, str_attr: str) -> list[str]:
    list_vals = _normalize_artists(getattr(mf, list_attr, None))
    str_vals = _split_artist_string(getattr(mf, str_attr, ""))
    if len(list_vals) > 1 or (list_vals and len(str_vals) <= 1):
        return list_vals
    return str_vals


def _sanitize_segment(value: str, fallback: str = "") -> str:
    cleaned_chars: list[str] = []
    for ch in value:
        code = ord(ch)
        if code < 0x20 or code == 0x7F:
            continue
        if ch in '/\\:*?"<>|':
            cleaned_chars.append("_")
        else:
            cleaned_chars.append(ch)
    cleaned = " ".join("".join(cleaned_chars).split()).strip(". ")
    if not cleaned or cleaned in (".", ".."):
        return fallback
    return cleaned


def _sanitize_ext(ext: str) -> str:
    ext = (ext or "").strip()
    if not ext:
        return ""
    if not ext.startswith("."):
        ext = "." + ext
    body = "".join(ch.lower() for ch in ext[1:] if ch.isalnum() or ch in ("-", "_"))
    return f".{body}" if body else ""


def render_path(tmpl: str, tags: dict[str, Any], ext: str) -> str:
    if not tmpl or not tmpl.strip():
        tmpl = DEFAULT_PATH_TEMPLATE

    artist = _join_artists(_normalize_artists(tags.get("artists"), tags.get("artist", ""))) or "Unknown Artist"
    album_artist = _join_artists(
        _normalize_artists(tags.get("albumArtists"), tags.get("albumArtist", ""))
    ) or artist
    album = _str_or_empty(tags.get("album")) or "Unknown Album"
    title = _str_or_empty(tags.get("title")) or "Untitled"
    genre = _str_or_empty(tags.get("genre")) or "Unknown Genre"
    year_val = _int_or_zero(tags.get("year"))
    year = str(year_val) if year_val > 0 else "0000"
    track_val = _int_or_zero(tags.get("track"))
    track = f"{track_val:02d}" if track_val > 0 else "00"
    disc_val = _int_or_zero(tags.get("disc"))
    disc = str(disc_val) if disc_val > 0 else "1"

    mapping = {
        "$albumartist": _sanitize_segment(album_artist, "Unknown Artist"),
        "$artist": _sanitize_segment(artist, "Unknown Artist"),
        "$album": _sanitize_segment(album, "Unknown Album"),
        "$year": _sanitize_segment(year, "0000"),
        "$track": _sanitize_segment(track, "00"),
        "$disc": _sanitize_segment(disc, "1"),
        "$title": _sanitize_segment(title, "Untitled"),
        "$genre": _sanitize_segment(genre, "Unknown Genre"),
    }

    pattern = re.compile(
        "|".join(re.escape(k) for k in sorted(mapping.keys(), key=len, reverse=True))
    )
    rendered = pattern.sub(lambda m: mapping[m.group(0)], tmpl)

    raw_parts = re.split(r"[/\\]+", rendered)
    parts: list[str] = []
    for part in raw_parts:
        clean = _sanitize_segment(part, "")
        if not clean or clean in (".", ".."):
            continue
        parts.append(clean)

    if not parts:
        parts = ["Untitled"]

    parts[-1] = parts[-1] + _sanitize_ext(ext)
    return "/".join(parts)


def read_mediafile_tags(path: str) -> dict[str, Any]:
    from mediafile import MediaFile

    filename = os.path.basename(path)
    ext = os.path.splitext(filename)[1].lstrip(".").lower()
    try:
        mf = MediaFile(path)
    except Exception as exc:
        print(f"warning: failed to read {path}: {exc}", file=sys.stderr)
        return {
            "path": path,
            "filename": filename,
            "title": "",
            "artist": "",
            "artists": [],
            "album": "",
            "albumArtist": "",
            "albumArtists": [],
            "genre": "",
            "year": 0,
            "track": 0,
            "trackTotal": 0,
            "disc": 0,
            "discTotal": 0,
            "duration": 0,
            "format": ext,
        }

    artists = _read_mediafile_artists(mf, "artists", "artist")
    album_artists = _read_mediafile_artists(mf, "albumartists", "albumartist")

    return {
        "path": path,
        "filename": filename,
        "title": _str_or_empty(getattr(mf, "title", "")),
        "artist": _join_artists(artists),
        "artists": artists,
        "album": _str_or_empty(getattr(mf, "album", "")),
        "albumArtist": _join_artists(album_artists),
        "albumArtists": album_artists,
        "genre": _str_or_empty(getattr(mf, "genre", "")),
        "year": _int_or_zero(getattr(mf, "year", 0)),
        "track": _int_or_zero(getattr(mf, "track", 0)),
        "trackTotal": _int_or_zero(getattr(mf, "tracktotal", 0)),
        "disc": _int_or_zero(getattr(mf, "disc", 0)),
        "discTotal": _int_or_zero(getattr(mf, "disctotal", 0)),
        "duration": _int_or_zero(round(float(getattr(mf, "length", 0) or 0))),
        "format": _str_or_empty(getattr(mf, "format", "")) or ext,
        "mbRecordingId": _str_or_empty(getattr(mf, "mb_trackid", "")),
        "mbReleaseId": _str_or_empty(getattr(mf, "mb_albumid", "")),
    }


def _configure_beets(use_acoustid: bool, acoustid_key: str) -> None:
    import beets
    from beets import plugins

    beets.config.clear()
    beets.config.read(user=False, defaults=True)

    plugins_list: list[str] = ["musicbrainz"]
    if use_acoustid and shutil.which("fpcalc"):
        if acoustid_key:
            beets.config["acoustid"]["apikey"] = acoustid_key
        beets.config["chroma"]["auto"] = True
        plugins_list.append("chroma")

    beets.config["plugins"] = plugins_list
    try:
        try:
            plugins.load_plugins(plugins_list)
        except TypeError:
            plugins.load_plugins()
    except Exception as exc:
        print(
            f"warning: could not load beets plugins {plugins_list!r}: {exc}",
            file=sys.stderr,
        )
        # Retry individually so e.g. older beets < 2.4 (no 'musicbrainz' plugin) still loads 'chroma'.
        loaded: list[str] = []
        for name in plugins_list:
            try:
                beets.config["plugins"] = [name]
                try:
                    plugins.load_plugins([name])
                except TypeError:
                    plugins.load_plugins()
                loaded.append(name)
            except Exception as pexc:
                print(
                    f"warning: could not load beets plugin {name!r}: {pexc}",
                    file=sys.stderr,
                )
        beets.config["plugins"] = loaded

    try:
        plugins.find_plugins()
    except Exception as exc:
        print(f"warning: could not initialize beets plugins: {exc}", file=sys.stderr)


def _track_info_to_tags(
    info: Any,
    before: dict[str, Any],
    album_info: Any | None = None,
) -> dict[str, Any]:
    album = ""
    album_artists: list[str] = []
    year = 0
    mb_release_id = ""
    genre = before.get("genre", "")
    track_total = before.get("trackTotal", 0)
    disc_total = before.get("discTotal", 0)

    if album_info is not None:
        album = _str_or_empty(getattr(album_info, "album", ""))
        album_artists = _extract_info_artists(album_info)
        year = _int_or_zero(getattr(album_info, "year", 0))
        mb_release_id = _str_or_empty(getattr(album_info, "album_id", ""))
        if getattr(album_info, "tracks", None):
            track_total = len(album_info.tracks)
        if getattr(album_info, "mediums", None):
            disc_total = _int_or_zero(album_info.mediums)

    title = _str_or_empty(getattr(info, "title", "")) or before.get("title", "")
    artists = (
        _extract_info_artists(info)
        or album_artists
        or _normalize_artists(before.get("artists"), before.get("artist", ""))
    )
    artist = _join_artists(artists)
    track_num = _int_or_zero(getattr(info, "index", 0)) or _int_or_zero(
        getattr(info, "medium_index", 0)
    ) or before.get("track", 0)
    disc_num = _int_or_zero(getattr(info, "medium", 0)) or before.get("disc", 0) or 1
    mb_recording_id = _str_or_empty(getattr(info, "track_id", "")) or before.get(
        "mbRecordingId", ""
    )

    if not album:
        album = _str_or_empty(getattr(info, "album", "")) or before.get("album", "")
    if not album_artists:
        album_artists = (
            _normalize_artists(
                getattr(info, "albumartists", None),
                getattr(info, "albumartist", ""),
            )
            or artists
            or _normalize_artists(before.get("albumArtists"), before.get("albumArtist", ""))
        )
    album_artist = _join_artists(album_artists)
    if not year:
        year = _int_or_zero(getattr(info, "year", 0)) or before.get("year", 0)
    if not mb_release_id:
        mb_release_id = _str_or_empty(getattr(info, "album_id", "")) or before.get(
            "mbReleaseId", ""
        )

    return {
        "path": before.get("path", ""),
        "filename": before.get("filename", ""),
        "title": title,
        "artist": artist,
        "artists": artists,
        "album": album,
        "albumArtist": album_artist,
        "albumArtists": album_artists,
        "genre": genre,
        "year": year,
        "track": track_num,
        "trackTotal": track_total,
        "disc": disc_num,
        "discTotal": disc_total,
        "duration": before.get("duration", 0),
        "format": before.get("format", ""),
        "mbRecordingId": mb_recording_id,
        "mbReleaseId": mb_release_id,
    }


def _cover_url_for_release(mbid: str) -> str:
    mbid = _str_or_empty(mbid)
    if not mbid or not _UUID_RE.match(mbid):
        return ""
    return f"https://coverartarchive.org/release/{mbid}/front-250"


def _distance_to_float(dist: Any) -> float:
    if dist is None:
        return 1.0
    if hasattr(dist, "distance"):
        dist = dist.distance
    try:
        return max(0.0, min(1.0, float(dist)))
    except (TypeError, ValueError):
        return 1.0


def _confidence_from_distance(distance: float) -> float:
    return round(max(0.0, min(100.0, (1.0 - distance) * 100.0)), 2)


def _extract_candidates(result: Any) -> list[Any]:
    # Handle beets 1.x / 2.x return shapes for tag_album and tag_item.
    if hasattr(result, "candidates"):
        return list(result.candidates or [])
    if isinstance(result, tuple):
        if len(result) == 4:
            # tag_album: (artist, album, candidates, recommendation)
            return list(result[2] or [])
        if len(result) == 2:
            # tag_item: (candidates, recommendation)
            return list(result[0] or [])
        for part in result:
            if isinstance(part, (list, tuple)):
                return list(part)
    if isinstance(result, list):
        return result
    return []


def _call_tag_item(tag_item_fn: Any, item: Any) -> Any:
    try:
        from beets.autotag.source import Source
    except ImportError:
        Source = None  # type: ignore[assignment]
    if Source is not None and hasattr(Source, "from_item"):
        return tag_item_fn(Source.from_item(item))
    return tag_item_fn(item)


def _call_tag_album(tag_album_fn: Any, items: list[Any]) -> Any:
    try:
        from beets.autotag.source import Source
    except ImportError:
        Source = None  # type: ignore[assignment]
    if Source is not None and hasattr(Source, "from_items"):
        return tag_album_fn(Source.from_items(items))
    return tag_album_fn(items)


def cmd_identify(payload: dict[str, Any]) -> dict[str, Any]:
    from beets.autotag import tag_album, tag_item
    from beets.library import Item

    files = [str(f) for f in payload.get("files") or [] if f]
    use_acoustid = bool(payload.get("useAcoustID", True))
    acoustid_key = _str_or_empty(payload.get("acoustIDKey", ""))
    path_template = _str_or_empty(payload.get("pathTemplate", "")) or DEFAULT_PATH_TEMPLATE
    singleton_template = (
        _str_or_empty(payload.get("singletonTemplate", "")) or DEFAULT_SINGLETON_TEMPLATE
    )

    current_tags = [read_mediafile_tags(p) for p in files]
    tags_by_path = {t["path"]: t for t in current_tags}

    if not files:
        return {"currentTags": [], "candidates": []}

    _configure_beets(use_acoustid=use_acoustid, acoustid_key=acoustid_key)

    items = []
    for p in files:
        items.append(Item.from_path(p))

    candidates_out: list[dict[str, Any]] = []

    if len(items) == 1:
        res = _call_tag_item(tag_item, items[0])
        raw_candidates = _extract_candidates(res)
        before = current_tags[0]
        ext = os.path.splitext(before["path"])[1]
        for idx, match in enumerate(raw_candidates):
            dist = _distance_to_float(getattr(match, "distance", 1.0))
            info = getattr(match, "info", match)
            after = _track_info_to_tags(info, before, album_info=None)
            mb_release_id = after.get("mbReleaseId", "")
            cand_id = (
                _str_or_empty(getattr(info, "track_id", ""))
                or mb_release_id
                or f"singleton-{idx + 1}"
            )
            dest_rel = render_path(singleton_template, after, ext)
            candidates_out.append(
                {
                    "id": cand_id,
                    "dataSource": _str_or_empty(getattr(info, "data_source", "")) or "MusicBrainz",
                    "album": after.get("album", ""),
                    "artist": after.get("artist", ""),
                    "year": after.get("year", 0),
                    "country": _str_or_empty(getattr(info, "country", "")),
                    "media": _str_or_empty(getattr(info, "media", "")),
                    "label": _str_or_empty(getattr(info, "label", "")),
                    "trackCount": 1,
                    "confidence": _confidence_from_distance(dist),
                    "distance": round(dist, 4),
                    "coverUrl": _cover_url_for_release(mb_release_id),
                    "tracks": [
                        {
                            "sourcePath": before["path"],
                            "before": before,
                            "after": after,
                            "destPath": dest_rel,
                            "distance": round(dist, 4),
                        }
                    ],
                }
            )
    else:
        res = _call_tag_album(tag_album, items)
        raw_candidates = _extract_candidates(res)
        for idx, match in enumerate(raw_candidates):
            dist = _distance_to_float(getattr(match, "distance", 1.0))
            info = getattr(match, "info", None)
            mapping = getattr(match, "mapping", {}) or {}
            album_id = _str_or_empty(getattr(info, "album_id", "")) if info else ""
            cand_id = album_id or f"album-{idx + 1}"

            track_matches: list[dict[str, Any]] = []
            for item, track_info in mapping.items():
                item_path = getattr(item, "path", b"")
                if isinstance(item_path, bytes):
                    item_path = item_path.decode("utf-8", errors="surrogateescape")
                before = tags_by_path.get(item_path) or read_mediafile_tags(item_path)
                after = _track_info_to_tags(track_info, before, album_info=info)
                ext = os.path.splitext(item_path)[1]
                dest_rel = render_path(path_template, after, ext)
                track_matches.append(
                    {
                        "sourcePath": item_path,
                        "before": before,
                        "after": after,
                        "destPath": dest_rel,
                        "distance": round(dist, 4),
                    }
                )

            track_matches.sort(key=lambda t: (t["after"].get("disc", 1), t["after"].get("track", 0)))

            candidates_out.append(
                {
                    "id": cand_id,
                    "dataSource": _str_or_empty(getattr(info, "data_source", "")) or "MusicBrainz",
                    "album": _str_or_empty(getattr(info, "album", "")),
                    "artist": _join_artists(_extract_info_artists(info)),
                    "year": _int_or_zero(getattr(info, "year", 0)),
                    "country": _str_or_empty(getattr(info, "country", "")),
                    "media": _str_or_empty(getattr(info, "media", "")),
                    "label": _str_or_empty(getattr(info, "label", "")),
                    "trackCount": len(getattr(info, "tracks", []) or track_matches),
                    "confidence": _confidence_from_distance(dist),
                    "distance": round(dist, 4),
                    "coverUrl": _cover_url_for_release(album_id),
                    "tracks": track_matches,
                }
            )

    candidates_out.sort(key=lambda c: c["confidence"], reverse=True)
    return {
        "currentTags": current_tags,
        "candidates": candidates_out[:5],
    }


def _fetch_cover_art(url: str) -> bytes | None:
    if not url:
        return None
    if not _is_trusted_cover_url(url):
        print(f"warning: rejected untrusted cover art URL: {url}", file=sys.stderr)
        return None
    try:
        from urllib.parse import urljoin

        import requests

        headers = {"User-Agent": "Onzoku/1.0 (+https://github.com/Pulsar-DT/onzoku)"}
        current_url = url
        resp = None
        for _ in range(MAX_COVER_REDIRECTS + 1):
            resp = requests.get(
                current_url,
                timeout=COVER_ART_TIMEOUT_SECONDS,
                stream=True,
                allow_redirects=False,
                headers=headers,
            )
            if resp.status_code in (301, 302, 303, 307, 308):
                location = resp.headers.get("Location", "").strip()
                resp.close()
                if not location:
                    return None
                next_url = urljoin(current_url, location)
                if not _is_trusted_cover_url(next_url):
                    print(
                        f"warning: rejected untrusted cover art redirect: {next_url}",
                        file=sys.stderr,
                    )
                    return None
                current_url = next_url
                continue
            break
        else:
            print(f"warning: too many redirects fetching cover art from {url}", file=sys.stderr)
            return None

        try:
            resp.raise_for_status()
            chunks: list[bytes] = []
            total = 0
            for chunk in resp.iter_content(chunk_size=65536):
                if not chunk:
                    continue
                total += len(chunk)
                if total > MAX_COVER_ART_BYTES:
                    print(
                        f"warning: cover art exceeds {MAX_COVER_ART_BYTES} bytes, skipping",
                        file=sys.stderr,
                    )
                    return None
                chunks.append(chunk)
            return b"".join(chunks) if chunks else None
        finally:
            resp.close()
    except Exception as exc:
        print(f"warning: failed to fetch cover art from {url}: {exc}", file=sys.stderr)
        return None


def _safe_dest_path(target_dir: str, rel_path: str) -> str:
    abs_target = os.path.abspath(target_dir)
    abs_dest = os.path.abspath(os.path.join(abs_target, *rel_path.split("/")))
    if os.path.commonpath([abs_target, abs_dest]) != abs_target or abs_dest == abs_target:
        raise ValueError(f"destination path escapes targetDir: {rel_path}")
    return abs_dest


def _unique_dest_path(abs_src: str, abs_dest: str) -> str:
    if os.path.normcase(abs_src) == os.path.normcase(abs_dest):
        return abs_dest
    if not os.path.exists(abs_dest):
        return abs_dest
    stem, ext = os.path.splitext(abs_dest)
    counter = 2
    while True:
        candidate = f"{stem} ({counter}){ext}"
        if not os.path.exists(candidate):
            return candidate
        counter += 1


def _cleanup_empty_dirs(start_dir: str, stop_root: str) -> None:
    abs_root = os.path.abspath(stop_root)
    cur = os.path.abspath(start_dir)
    while cur != abs_root:
        try:
            if os.path.commonpath([abs_root, cur]) != abs_root:
                break
        except ValueError:
            break
        try:
            os.rmdir(cur)
        except OSError:
            break
        parent = os.path.dirname(cur)
        if parent == cur:
            break
        cur = parent


def cmd_apply(payload: dict[str, Any]) -> dict[str, Any]:
    from mediafile import Image, ImageType, MediaFile

    tracks = payload.get("tracks") or []
    organize_files = bool(payload.get("organizeFiles", False))
    fetch_art = bool(payload.get("fetchArt", False))
    cover_url = _str_or_empty(payload.get("coverUrl", ""))
    target_dir = _str_or_empty(payload.get("targetDir", ""))
    path_template = _str_or_empty(payload.get("pathTemplate", "")) or DEFAULT_PATH_TEMPLATE
    singleton_template = (
        _str_or_empty(payload.get("singletonTemplate", "")) or DEFAULT_SINGLETON_TEMPLATE
    )

    art_bytes = _fetch_cover_art(cover_url) if (fetch_art and cover_url) else None
    use_singleton = len(tracks) == 1
    tmpl = singleton_template if use_singleton else path_template

    applied_paths: list[str] = []
    moved: list[dict[str, str]] = []
    cleanup_dirs: list[str] = []

    for track in tracks:
        src_path = _str_or_empty(track.get("path", ""))
        if not src_path:
            raise ValueError("track entry missing source path")
        if not os.path.isfile(src_path):
            raise FileNotFoundError(f"audio file not found: {src_path}")

        artists = _normalize_artists(track.get("artists"), track.get("artist", ""))
        artist_str = _join_artists(artists)
        album_artists = _normalize_artists(
            track.get("albumArtists"), track.get("albumArtist", "")
        )
        album_artist_str = _join_artists(album_artists)

        mf = MediaFile(src_path)
        mf.title = _str_or_empty(track.get("title", "")) or None
        mf.artist = artist_str or None
        if hasattr(mf, "artists"):
            mf.artists = artists or None
        mf.album = _str_or_empty(track.get("album", "")) or None
        mf.albumartist = album_artist_str or None
        if hasattr(mf, "albumartists"):
            mf.albumartists = album_artists or None
        mf.genre = _str_or_empty(track.get("genre", "")) or None

        year = _int_or_zero(track.get("year", 0))
        if year > 0:
            mf.year = year

        track_num = _int_or_zero(track.get("track", 0))
        if track_num > 0:
            mf.track = track_num

        track_total = _int_or_zero(track.get("trackTotal", 0))
        if track_total > 0:
            mf.tracktotal = track_total

        disc = _int_or_zero(track.get("disc", 0))
        if disc > 0:
            mf.disc = disc

        disc_total = _int_or_zero(track.get("discTotal", 0))
        if disc_total > 0:
            mf.disctotal = disc_total

        mb_rec = _str_or_empty(track.get("mbRecordingId", ""))
        if mb_rec:
            mf.mb_trackid = mb_rec

        mb_rel = _str_or_empty(track.get("mbReleaseId", ""))
        if mb_rel:
            mf.mb_albumid = mb_rel

        if art_bytes:
            mf.images = [Image(data=art_bytes, desc="Cover", type=ImageType.front)]

        mf.save()

        final_path = os.path.abspath(src_path)
        if organize_files and target_dir:
            ext = os.path.splitext(src_path)[1]
            rel_path = render_path(tmpl, track, ext)
            abs_dest = _safe_dest_path(target_dir, rel_path)
            abs_dest = _unique_dest_path(final_path, abs_dest)
            if os.path.normcase(final_path) != os.path.normcase(abs_dest):
                os.makedirs(os.path.dirname(abs_dest), exist_ok=True)
                old_dir = os.path.dirname(final_path)
                shutil.move(final_path, abs_dest)
                moved.append({"from": final_path, "to": abs_dest})
                cleanup_dirs.append(old_dir)
                final_path = abs_dest

        applied_paths.append(final_path)

    if organize_files and target_dir:
        for d in cleanup_dirs:
            _cleanup_empty_dirs(d, target_dir)

    return {
        "appliedPaths": applied_paths,
        "moved": moved,
    }


def main() -> int:
    if len(sys.argv) < 2:
        print("usage: helper.py <identify|apply>", file=sys.stderr)
        return 2

    command = sys.argv[1]
    raw_stdin = sys.stdin.read()
    try:
        payload = json.loads(raw_stdin) if raw_stdin.strip() else {}
    except json.JSONDecodeError as exc:
        print(f"invalid JSON stdin: {exc}", file=sys.stderr)
        return 2

    orig_stdout = sys.stdout
    try:
        with contextlib.redirect_stdout(sys.stderr):
            if command == "identify":
                result = cmd_identify(payload)
            elif command == "apply":
                result = cmd_apply(payload)
            else:
                print(f"unknown command: {command}", file=sys.stderr)
                return 2
    except Exception as exc:
        traceback.print_exc(file=sys.stderr)
        print(f"error: {exc}", file=sys.stderr)
        return 1

    orig_stdout.write(json.dumps(result))
    orig_stdout.flush()
    return 0


if __name__ == "__main__":
    sys.exit(main())
