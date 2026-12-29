#!/usr/bin/env python3
"""Onzoku beets tagging helper CLI.

Reads a JSON payload from stdin and writes a JSON response to stdout.
All diagnostic output goes to stderr so stdout always contains clean JSON.

Commands:
    identify - Read current tags and query AcoustID / MusicBrainz / beets autotagger for match candidates.
    search   - Run interactive MusicBrainz search or direct release/recording MBID lookup.
    apply    - Write tags via mediafile, optionally embed cover art and organize files.
"""

from __future__ import annotations

import contextlib
from difflib import SequenceMatcher
import json
import os
import re
import shutil
import sys
import time
import traceback
from typing import Any
import unicodedata

MAX_COVER_ART_BYTES = 10 * 1024 * 1024  # 10 MB
COVER_ART_TIMEOUT_SECONDS = 10
MAX_COVER_REDIRECTS = 5
DEFAULT_PATH_TEMPLATE = "$albumartist/$album ($year)/$track - $title"
DEFAULT_SINGLETON_TEMPLATE = "$artist/$title"
ARTIST_SEPARATOR = "; "

USER_AGENT = "Onzoku/1.0 (+https://github.com/Pulsar-DT/onzoku)"
MB_API_BASE = "https://musicbrainz.org/ws/2"
MB_HTTP_TIMEOUT_SECONDS = 10
ACOUSTID_RATE_LIMIT_SECONDS = 0.35
MB_RATE_LIMIT_SECONDS = 1.05
DEFAULT_ACOUSTID_API_KEY = "1vOwZtEn"
ACOUSTID_MIN_SCORE = 0.50

GARBAGE_CONFIDENCE_FLOOR = 15.0
GARBAGE_CONFIDENCE_RELATIVE_FLOOR = 20.0
GARBAGE_CONFIDENCE_STRONG_THRESHOLD = 40.0

_last_acoustid_ts = 0.0
_last_mb_ts = 0.0

_UUID_RE = re.compile(
    r"^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$"
)
_MB_URL_RE = re.compile(
    r"(?:^|/)(release|recording)/([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})(?:[/?#]|$)",
    re.IGNORECASE,
)
_FILENAME_DISC_TRACK_RE = re.compile(r"^\s*(\d{1,2})-(\d{1,3})(?:\s|[-–—._)\]])")
_FILENAME_TRACK_ONLY_RE = re.compile(r"^\s*(?:\[(\d{1,3})\]|(\d{1,3}))(?:\s*[-–—._)\]]\s*|\s+)")

# Explicit multi-artist join tokens that are safe to split when only a combined
# string is available (never split on '&', ',', or '/' because single artists
# like "Simon & Garfunkel", "Earth, Wind & Fire", or "AC/DC" contain them).
_ARTIST_SPLIT_RE = re.compile(
    r"(?:\s*;\s*|\s+(?:feat\.|ft\.|featuring|×)\s+)",
    re.IGNORECASE,
)

# Filename hint extraction patterns.
_LEADING_TRACK_RE = re.compile(
    r"^\s*(?:\[\d{1,3}\]|\d{1,2}-\d{1,3}|\d{1,3})\s*(?:[-–—._)\]]\s*|\s+(?=\S))"
)
_NOISE_SUFFIX_RE = re.compile(
    r"(?:"
    r"\s*[\(\[【](?:"
    r"official\s*(?:music\s*)?video|official\s*m/?v|official\s*audio|"
    r"music\s*video|lyric\s*video|lyrics?|visualizer|audio|m/?v|mv|"
    r"hd|4k|hq|flac|mp3|wav|alac|aac|opus|ogg|lossless|hi-?res|web|cd|"
    r"\d{2,4}\s*kbps|\d{2}\s*bit(?:\s*[-/]\s*\d{2,3}\s*khz)?|"
    r"youtube|yt-dlp|オリジナル曲?|公式|歌詞付き?|フル|full"
    r")[\)\]】]"
    r"|\s*\[[A-Za-z0-9_-]{11}\]"
    r")+\s*$",
    re.IGNORECASE,
)
_FEAT_INLINE_RE = re.compile(
    r"\s*(?:[\(\[]\s*(?:feat\.?|ft\.?|featuring)\s*\.?\s*([^\)\]]+?)\s*[\)\]]"
    r"|\b(?:feat\.?|ft\.?|featuring)\s*\.?\s*(.+?))$",
    re.IGNORECASE,
)
_CJK_SLASH_PIPE_RE = re.compile(r"\s*[⧸／｜]\s*|\s+[|/]\s+")
_DASH_SPLIT_RE = re.compile(r"\s+[-–—]\s+")

VARIOUS_ARTISTS_MBID = "89ad4ac3-39f7-470e-963a-56509c546377"
LENGTH_SCORE_THRESHOLD_MS = 30000

_VARIOUS_ARTISTS_NAMES = {
    # English
    "various artists",
    "various artist",
    "various",
    "various performers",
    "va",
    "v.a.",
    "v.a",
    "v/a",
    "compilation",
    # German
    "verschiedene interpreten",
    "verschiedene kunstler",
    "verschiedene künstler",
    "diverse",
    "diverse interpreten",
    # French
    "artistes varies",
    "artistes variés",
    "artistes divers",
    "multi-interpretes",
    "multi-interprètes",
    "multi-artistes",
    # Spanish
    "varios artistas",
    "artistas varios",
    "interpretes varios",
    "intérpretes varios",
    "varios interpretes",
    "varios intérpretes",
    # Portuguese
    "varios artistas",
    "vários artistas",
    "artistas varios",
    "artistas vários",
    "varios interpretes",
    "vários intérpretes",
    # Italian
    "artisti vari",
    "autori vari",
    "vari",
    # Dutch
    "diverse artiesten",
    "verschillende artiesten",
    # Polish
    "rozni wykonawcy",
    "różni wykonawcy",
    # Russian
    "разные исполнители",
    "сборник",
    # Nordic
    "blandade artister",
    "diverse kunstnere",
    "forskellige kunstnere",
    "eri esittajia",
    "eri esittäjiä",
    # Czech / Slovak
    "ruzni interpreti",
    "různí interpreti",
    # Turkish
    "cesitli sanatcilar",
    "çeşitli sanatçılar",
    # Japanese
    "オムニバス",
    "ヴァリアス・アーティスト",
    "ヴァリアス・アーティスツ",
    "様々なアーティスト",
    # Chinese
    "群星",
    "群星合唱",
    "合辑",
    "合輯",
    "羣星",
    # Korean
    "여러 아티스트",
    "옴니버스",
    "각종 아티스트",
}
_VARIOUS_ARTISTS_SET = _VARIOUS_ARTISTS_NAMES

_GENERIC_ALBUM_NAMES = {
    "",
    "unknown",
    "unknown album",
    "untitled",
    "single",
    "singles",
    "misc",
    "miscellaneous",
    "none",
    "n/a",
    "downloads",
    "music",
    "tracks",
    "various",
    "various artists",
    "va",
}

_PENALIZED_SECONDARY_TYPES = {
    "compilation",
    "dj-mix",
    "mixtape/street",
    "live",
    "remix",
    "interview",
    "audio drama",
    "spokenword",
    "demo",
}

_COMPILATION_SECONDARY_TYPES = {
    "compilation",
    "soundtrack",
    "dj-mix",
    "mixtape/street",
}

_QUALIFIER_PATTERNS: list[tuple[str, re.Pattern[str]]] = [
    ("instrumental", re.compile(r"\b(?:instrumental|inst\.?|karaoke|off\s*vocal|minus\s*one|backing\s*track)\b", re.IGNORECASE)),
    ("a_cappella", re.compile(r"\b(?:a\s*capp?ella|acapella)\b", re.IGNORECASE)),
    ("remix", re.compile(r"\b(?:remix|rmx|club\s*mix|dub\s*mix|rework|vip\s*mix|bootleg\s*mix|megamix|\w+\s+mix)\b", re.IGNORECASE)),
    ("live", re.compile(r"\b(?:live|in\s+concert|bbc\s+session|live\s+session)\b", re.IGNORECASE)),
    ("acoustic", re.compile(r"\b(?:acoustic|unplugged|stripped)\b", re.IGNORECASE)),
    ("demo", re.compile(r"\b(?:demo|rough\s*mix|early\s*version)\b", re.IGNORECASE)),
    ("sped_up", re.compile(r"\b(?:sped\s*up|speed\s*up|nightcore|slowed(?:\s*(?:\+|&|and)\s*reverb)?)\b", re.IGNORECASE)),
    ("cover", re.compile(r"\b(?:cover|tribute)\b", re.IGNORECASE)),
]

_QUALIFIER_SEGMENT_RE = re.compile(r"[\(\[【]([^\)\]】]+)[\)\]】]|(?:\s+[-–—]\s+([^-\–—]+))$")

_MEDIA_FORMAT_SCORES: dict[str, float] = {
    "digital media": 8.0,
    "cd": 8.0,
    "enhanced cd": 7.5,
    "shm-cd": 7.5,
    "blu-spec cd": 7.5,
    "blu-spec cd2": 7.5,
    "hdcd": 7.0,
    "sacd": 7.0,
    "hybrid sacd": 7.0,
    "cd-r": 5.0,
    '12" vinyl': 3.0,
    "vinyl": 3.0,
    '7" vinyl': 2.5,
    '10" vinyl': 2.5,
    "cassette": 1.5,
    "minidisc": 1.5,
}

_PREFERRED_COUNTRY_SCORES: dict[str, float] = {
    "XW": 3.0,
    "US": 2.2,
    "GB": 2.0,
    "XE": 1.8,
    "JP": 1.8,
}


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


def _normalize_text(value: str) -> str:
    text = unicodedata.normalize("NFKC", value or "")
    text = " ".join(text.casefold().split())
    return text.strip()


def _strip_feat(text: str) -> tuple[str, str]:
    """Strip trailing 'feat. ...' / 'ft. ...' / 'featuring ...' from a string.

    Returns (base_text, featured_text). Handles both 'feat. X' and 'feat.X'.
    """
    raw = (text or "").strip()
    if not raw:
        return "", ""
    m = _FEAT_INLINE_RE.search(raw)
    if not m:
        return raw, ""
    base = raw[: m.start()].strip(" -–—/|,;")
    feat = (m.group(1) or m.group(2) or "").strip()
    if not base:
        return raw, ""
    return base, feat


def _clean_filename_stem(filename: str) -> str:
    base = os.path.basename(filename or "")
    stem = os.path.splitext(base)[0].strip()
    if not stem:
        return ""
    # Strip leading track numbers (avoid stripping 4-digit years like "1984 - Artist").
    if not re.match(r"^\s*(?:19|20)\d{2}\b", stem):
        stripped = _LEADING_TRACK_RE.sub("", stem, count=1).strip()
        if stripped:
            stem = stripped
    # Repeatedly strip trailing YouTube/rip noise suffixes.
    for _ in range(4):
        nxt = _NOISE_SUFFIX_RE.sub("", stem).strip()
        if nxt == stem or not nxt:
            break
        stem = nxt
    return stem


def parse_filename_hints(filename: str) -> list[dict[str, str]]:
    """Extract ordered (artist, title) search hints from an audio filename.

    Handles standard 'Artist - Title', yt-dlp / CJK slash & pipe formats like
    '虚無さん ⧸ ¿？ feat.flower.flac' (U+29F8, U+FF0F, U+FF5C), leading track
    numbers, and YouTube/rip suffixes.
    """
    stem = _clean_filename_stem(filename)
    if not stem:
        return []

    hints: list[dict[str, str]] = []
    seen: set[tuple[str, str]] = set()

    def add_hint(artist: str, title: str, raw_artist: str = "") -> None:
        a = artist.strip()
        t = title.strip()
        ra = (raw_artist or a).strip()
        if not t and not a:
            return
        key = (_normalize_text(a), _normalize_text(t))
        if key in seen:
            return
        seen.add(key)
        entry: dict[str, str] = {"artist": a, "title": t}
        if ra and ra != a:
            entry["raw_artist"] = ra
        hints.append(entry)

    # 1. CJK / yt-dlp slash & pipe separators: ⧸ (U+29F8), ／ (U+FF0F), ｜ (U+FF5C), ' | ', ' / '
    slash_parts = [p.strip() for p in _CJK_SLASH_PIPE_RE.split(stem, maxsplit=1) if p.strip()]
    if len(slash_parts) == 2:
        left, right = slash_parts
        left_base, left_feat = _strip_feat(left)
        right_base, right_feat = _strip_feat(right)

        # In Vocaloid / Japanese YouTube / yt-dlp titles, "Title ⧸ Artist feat.X" is
        # the overwhelmingly common convention. Only flip primary order if left has
        # 'feat.' and right does not.
        if left_feat and not right_feat:
            add_hint(left_base, right_base or right, raw_artist=left)
            add_hint(right_base, left_base or left, raw_artist=right)
        else:
            add_hint(right_base, left_base or left, raw_artist=right)
            add_hint(left_base, right_base or right, raw_artist=left)
        return hints

    # 2. Standard dash separators: ' - ', ' – ', ' — '
    dash_parts = [p.strip() for p in _DASH_SPLIT_RE.split(stem) if p.strip()]
    if len(dash_parts) >= 2:
        left = dash_parts[0]
        right = " - ".join(dash_parts[1:])
        left_base, _ = _strip_feat(left)
        right_base, right_feat = _strip_feat(right)

        # Primary: Artist - Title (also extract feat from title if present).
        raw_artist = f"{left} feat. {right_feat}".strip() if right_feat else left
        add_hint(left_base, right_base or right, raw_artist=raw_artist)

        # If 3+ dash segments (e.g. "Artist - Album - Title"), also try first & last.
        if len(dash_parts) >= 3:
            last_base, last_feat = _strip_feat(dash_parts[-1])
            raw_a3 = f"{left} feat. {last_feat}".strip() if last_feat else left
            add_hint(left_base, last_base or dash_parts[-1], raw_artist=raw_a3)

        # Secondary swapped: Title - Artist (in case filename was inverted).
        right_art_base, _ = _strip_feat(right)
        add_hint(right_art_base, left_base or left, raw_artist=right)
        return hints

    # 3. Fallback: whole cleaned stem as title.
    title_base, feat = _strip_feat(stem)
    add_hint(feat, title_base or stem)
    if feat:
        add_hint("", title_base or stem)
    return hints


def _strip_diacritics(value: str) -> str:
    decomposed = unicodedata.normalize("NFD", value or "")
    return "".join(ch for ch in decomposed if unicodedata.category(ch) != "Mn")


def _is_various_artists(value: str, mbid: str = "") -> bool:
    if mbid and mbid.strip().lower() == VARIOUS_ARTISTS_MBID:
        return True
    norm = _normalize_text(value)
    if not norm:
        return False
    if norm in _VARIOUS_ARTISTS_NAMES:
        return True
    folded = _strip_diacritics(norm)
    return folded in _VARIOUS_ARTISTS_NAMES


def _is_generic_album_name(value: str) -> bool:
    norm = _normalize_text(value)
    return norm in _GENERIC_ALBUM_NAMES or _is_various_artists(norm)


def _input_is_compilation(before: dict[str, Any] | None) -> bool:
    if not isinstance(before, dict):
        return False
    if _is_various_artists(_str_or_empty(before.get("albumArtist"))):
        return True
    if _is_various_artists(_str_or_empty(before.get("artist"))):
        return True
    for a in before.get("albumArtists") or []:
        if _is_various_artists(_str_or_empty(a)):
            return True
    return False


def _extract_version_qualifiers(text: str) -> set[str]:
    """Extract meaningful version qualifiers (Live, Remix, Acoustic, Instrumental, etc.) from title/album."""
    raw = unicodedata.normalize("NFKC", text or "")
    if not raw:
        return set()
    qualifiers: set[str] = set()
    segments: list[str] = []
    for m in _QUALIFIER_SEGMENT_RE.finditer(raw):
        seg = (m.group(1) or m.group(2) or "").strip()
        if seg:
            segments.append(seg)
    if not segments:
        return qualifiers
    combined = " ".join(segments)
    for name, pat in _QUALIFIER_PATTERNS:
        if pat.search(combined):
            qualifiers.add(name)
    return qualifiers


def _qualifier_penalty(query_text: str, cand_text: str) -> float:
    """Return a multiplier in (0, 1] penalizing version qualifier mismatches (e.g. Studio vs Remix/Live)."""
    if not query_text or not cand_text:
        return 1.0
    q_quals = _extract_version_qualifiers(query_text)
    c_quals = _extract_version_qualifiers(cand_text)
    diff = q_quals ^ c_quals
    if not diff:
        return 1.0
    if diff & {"instrumental", "a_cappella"}:
        return 0.62
    if diff & {"remix", "sped_up", "cover"}:
        return 0.72
    if diff & {"live", "acoustic", "demo"}:
        return 0.78
    return 0.85


def _tokenize_for_similarity(value: str) -> list[str]:
    folded = _strip_diacritics(_normalize_text(value))
    cleaned = re.sub(r"[^\w]+", " ", folded, flags=re.UNICODE)
    return [tok for tok in cleaned.split() if tok]


def _similarity2(a: str, b: str) -> float:
    """Picard-inspired multi-token + sequence similarity in [0.0, 1.0]."""
    na = _normalize_text(a)
    nb = _normalize_text(b)
    if not na or not nb:
        return 0.0
    if na == nb:
        return 1.0

    fa = _strip_diacritics(na)
    fb = _strip_diacritics(nb)
    if fa == fb:
        return 0.99

    seq_ratio = max(
        SequenceMatcher(None, na, nb).ratio(),
        SequenceMatcher(None, fa, fb).ratio(),
    )

    # Compact form without spaces/punctuation (handles punctuation variants like "Love. Angel. Music. Baby.").
    ca = re.sub(r"[\s\-_.'\"!?,:;()\[\]{}]+", "", fa)
    cb = re.sub(r"[\s\-_.'\"!?,:;()\[\]{}]+", "", fb)
    if ca and cb:
        if ca == cb:
            return 0.98
        seq_ratio = max(seq_ratio, SequenceMatcher(None, ca, cb).ratio())

    # Picard similarity2: greedy best token-to-token matching across word lists.
    alist = _tokenize_for_similarity(a)
    blist = _tokenize_for_similarity(b)
    token_ratio = 0.0
    if alist and blist:
        if len(alist) > len(blist):
            alist, blist = blist, alist
        remaining = list(blist)
        score_sum = 0.0
        for tok in alist:
            best_s = 0.0
            best_i = -1
            for idx, btok in enumerate(remaining):
                s = 1.0 if tok == btok else SequenceMatcher(None, tok, btok).ratio()
                if s > best_s:
                    best_s = s
                    best_i = idx
                    if s == 1.0:
                        break
            if best_i >= 0 and best_s >= 0.6:
                score_sum += best_s
                remaining.pop(best_i)
        denom = float(len(alist) + len(remaining) * 0.4)
        if denom > 0:
            token_ratio = min(1.0, score_sum / denom)

    # Blend sequence and token similarity, keeping strong sequence matches high.
    ratio = max(seq_ratio, 0.55 * token_ratio + 0.45 * seq_ratio)

    # Prefix / substring boost (critical for short stylized names like "¿?" vs "¿?shimon").
    short, long_s = (na, nb) if len(na) <= len(nb) else (nb, na)
    if len(short) >= 2 and long_s.startswith(short):
        prefix_score = 0.78 + 0.17 * (len(short) / len(long_s))
        ratio = max(ratio, prefix_score)
    elif len(short) >= 3 and short in long_s:
        sub_score = 0.70 + 0.18 * (len(short) / len(long_s))
        ratio = max(ratio, sub_score)

    return min(1.0, max(0.0, ratio))


def _string_similarity(a: str, b: str) -> float:
    return _similarity2(a, b)


def _title_similarity(query_title: str, cand_title: str) -> float:
    """Compare track titles while penalizing studio vs remix/live/instrumental mismatches."""
    base = _similarity2(query_title, cand_title)
    if base <= 0.0:
        return 0.0
    return min(1.0, max(0.0, base * _qualifier_penalty(query_title, cand_title)))


def _artist_similarity(
    query_artist: str,
    cand_artists: list[str],
    raw_query_artist: str = "",
) -> float:
    q_base, q_feat = _strip_feat(raw_query_artist or query_artist)
    if not q_base:
        q_base = (query_artist or "").strip()
    if not q_base and not q_feat:
        return 0.0

    cand_list = [a.strip() for a in (cand_artists or []) if a and a.strip()]
    if not cand_list:
        return 0.0

    # Expand candidate list with joined form and feat-stripped forms.
    cand_forms: list[str] = list(cand_list)
    if len(cand_list) > 1:
        cand_forms.append(" ".join(cand_list))
        cand_forms.append(", ".join(cand_list))
    for a in list(cand_list):
        base_a, feat_a = _strip_feat(a)
        if base_a and base_a != a:
            cand_forms.append(base_a)
        if feat_a:
            cand_forms.append(feat_a)

    # Best match for primary artist.
    primary_sim = 0.0
    if q_base:
        for cf in cand_forms:
            primary_sim = max(primary_sim, _string_similarity(q_base, cf))
        # Also test full raw query against joined candidates.
        if raw_query_artist and raw_query_artist != q_base:
            for cf in cand_forms:
                primary_sim = max(primary_sim, _string_similarity(raw_query_artist, cf))

    # Bonus if featured artist also matches one of the candidate artists.
    if q_feat:
        feat_sim = 0.0
        for cf in cand_forms:
            feat_sim = max(feat_sim, _string_similarity(q_feat, cf))
        if primary_sim > 0 and feat_sim >= 0.7:
            primary_sim = min(1.0, primary_sim + 0.08 * feat_sim)
        elif primary_sim == 0:
            primary_sim = feat_sim

    return min(1.0, max(0.0, primary_sim))


def _duration_score(actual_sec: float, target_sec: float) -> float:
    """Picard-grade duration similarity using LENGTH_SCORE_THRESHOLD_MS = 30000."""
    if not actual_sec or not target_sec or actual_sec <= 0 or target_sec <= 0:
        return 0.5
    diff_ms = abs(float(actual_sec) - float(target_sec)) * 1000.0
    if diff_ms <= 2000.0:
        return 1.0
    if diff_ms >= float(LENGTH_SCORE_THRESHOLD_MS):
        return 0.0
    return max(0.0, min(1.0, 1.0 - (diff_ms / float(LENGTH_SCORE_THRESHOLD_MS))))


def _gross_length_mismatch_multiplier(actual_sec: float, target_sec: float) -> float:
    """Picard gross length mismatch discriminator: ramps 1.0 -> 0.3 from 60s to 600s diff."""
    if not actual_sec or not target_sec or actual_sec <= 0 or target_sec <= 0:
        return 1.0
    diff = abs(float(actual_sec) - float(target_sec))
    if diff <= 60.0:
        return 1.0
    if diff >= 600.0:
        return 0.3
    return 1.0 - 0.7 * ((diff - 60.0) / 540.0)


def _normalize_identifier(value: Any) -> str:
    s = _str_or_empty(value)
    if not s:
        return ""
    return re.sub(r"[\s\-_]+", "", s).upper()


def _normalize_barcode(value: Any) -> str:
    s = re.sub(r"\D+", "", _str_or_empty(value))
    # Strip leading zeros so 12-digit UPC and 13-digit EAN match.
    return s.lstrip("0") if s else ""


def _extract_release_identifiers(
    release: dict[str, Any] | None,
    recording: dict[str, Any] | None = None,
) -> dict[str, Any]:
    rel = release if isinstance(release, dict) else {}
    rec = recording if isinstance(recording, dict) else {}
    rg = rel.get("release-group") or rel.get("release_group") or {}

    catnums: set[str] = set()
    raw_cat = _normalize_identifier(rel.get("catalognum") or rel.get("catalog-number"))
    if raw_cat:
        catnums.add(raw_cat)
    for li in rel.get("label-info") or []:
        if isinstance(li, dict):
            cn = _normalize_identifier(li.get("catalog-number"))
            if cn:
                catnums.add(cn)

    isrcs: set[str] = set()
    for raw_isrc in rec.get("isrcs") or []:
        ni = _normalize_identifier(raw_isrc)
        if ni:
            isrcs.add(ni)
    for medium in rel.get("media") or rel.get("mediums") or []:
        if not isinstance(medium, dict):
            continue
        for trk in medium.get("tracks") or medium.get("track") or []:
            if not isinstance(trk, dict):
                continue
            trec = trk.get("recording") if isinstance(trk.get("recording"), dict) else {}
            for raw_isrc in trec.get("isrcs") or []:
                ni = _normalize_identifier(raw_isrc)
                if ni:
                    isrcs.add(ni)

    return {
        "mb_release_id": _str_or_empty(rel.get("id")).lower(),
        "mb_release_group_id": _str_or_empty(rg.get("id") if isinstance(rg, dict) else "").lower(),
        "mb_recording_id": _str_or_empty(rec.get("id")).lower(),
        "barcode": _normalize_barcode(rel.get("barcode")),
        "catalognums": catnums,
        "isrcs": isrcs,
    }


def _score_tier1_identifiers(
    before: dict[str, Any] | None,
    release: dict[str, Any] | None,
    recording_id: str = "",
    recording: dict[str, Any] | None = None,
) -> tuple[float, float, float, bool]:
    """Tier-1 Identifier scoring: ISRC, Barcode, Catalog Number, MusicBrainz IDs.

    Returns (rank_bonus, conf_bonus, conf_multiplier, has_exact_match).
    """
    if not isinstance(before, dict):
        return (0.0, 0.0, 1.0, False)

    ids = _extract_release_identifiers(release, recording)
    rank_bonus = 0.0
    conf_bonus = 0.0
    conf_mult = 1.0
    has_exact = False

    b_rel_id = _str_or_empty(before.get("mbReleaseId")).lower()
    if b_rel_id and ids["mb_release_id"]:
        if b_rel_id == ids["mb_release_id"]:
            rank_bonus += 60.0
            conf_bonus += 12.0
            has_exact = True

    b_rg_id = _str_or_empty(before.get("mbReleaseGroupId")).lower()
    if b_rg_id and ids["mb_release_group_id"]:
        if b_rg_id == ids["mb_release_group_id"]:
            rank_bonus += 35.0
            conf_bonus += 6.0
            has_exact = True

    eff_rec_id = _str_or_empty(recording_id).lower() or ids["mb_recording_id"]
    b_rec_id = _str_or_empty(before.get("mbRecordingId")).lower()
    if b_rec_id and eff_rec_id:
        if b_rec_id == eff_rec_id:
            rank_bonus += 25.0
            conf_bonus += 8.0
            has_exact = True

    b_isrc = _normalize_identifier(before.get("isrc"))
    if b_isrc and ids["isrcs"]:
        if b_isrc in ids["isrcs"]:
            rank_bonus += 55.0
            conf_bonus += 14.0
            has_exact = True
        else:
            rank_bonus -= 20.0
            conf_mult = min(conf_mult, 0.78)

    b_barcode = _normalize_barcode(before.get("barcode"))
    if b_barcode and ids["barcode"]:
        if b_barcode == ids["barcode"]:
            rank_bonus += 50.0
            conf_bonus += 10.0
            has_exact = True
        else:
            rank_bonus -= 6.0
            conf_mult = min(conf_mult, 0.94)

    b_cat = _normalize_identifier(before.get("catalognum") or before.get("catalogNumber"))
    if b_cat and ids["catalognums"]:
        if b_cat in ids["catalognums"]:
            rank_bonus += 40.0
            conf_bonus += 8.0
            has_exact = True

    return (rank_bonus, conf_bonus, conf_mult, has_exact)


def _date_match_score(target_date: Any, release_date: Any) -> float:
    """Picard-style date matching factor in [0.10, 1.0]."""
    ty, tm, td = _parse_date_tuple(target_date)
    ry, rm, rd = _parse_date_tuple(release_date)
    has_target = ty < 9999
    has_rel = ry < 9999
    if not has_rel:
        return 0.10
    if not has_target:
        return 0.50
    if ty == ry:
        if tm < 12 and rm < 12 and td < 31 and rd < 31 and tm == rm and td == rd:
            return 1.0
        return 0.95
    diff = abs(ty - ry)
    if diff == 1:
        return 0.80
    if diff == 2:
        return 0.65
    return 0.25


def score_acoustid_confidence(
    acoustid_score: float,
    actual_dur: float,
    matched_dur: float,
    has_release: bool = True,
    *,
    before: dict[str, Any] | None = None,
    release_data: dict[str, Any] | None = None,
    rec_title: str = "",
    rec_artists: list[str] | None = None,
    recording_id: str = "",
    recording: dict[str, Any] | None = None,
    input_is_compilation: bool = False,
) -> float:
    """Compute honest Picard-grade confidence (0..100) for an AcoustID fingerprint match.

    A 0.95+ fingerprint match with matching duration (<= 5s diff) scores ~92-99%
    even when embedded tags are completely empty or romanized, while VA compilations,
    bootlegs, gross duration mismatches, and artist/album contradictions are penalized.
    """
    score = max(0.0, min(1.0, float(acoustid_score or 0.0)))
    conf = score * 100.0

    if actual_dur and matched_dur and actual_dur > 0 and matched_dur > 0:
        diff = abs(float(actual_dur) - float(matched_dur))
        if diff <= 3.0:
            pass
        elif diff <= 5.0:
            conf -= 1.5
        elif diff <= 10.0:
            conf -= 5.0
        elif diff <= 20.0:
            conf -= 12.0
        elif diff <= 30.0:
            conf -= 22.0
        else:
            conf -= 35.0
        conf *= _gross_length_mismatch_multiplier(actual_dur, matched_dur)

    if not has_release:
        conf -= 3.0

    # Tier 1: Identifier boost / mismatch cap.
    _, id_conf_bonus, id_conf_mult, has_exact_id = _score_tier1_identifiers(
        before, release_data, recording_id=recording_id, recording=recording
    )
    conf = conf * id_conf_mult + id_conf_bonus

    # Tier 2 & 3: Release quality, VA/compilation discipline, and contradiction discriminators.
    if isinstance(release_data, dict):
        rel_title = _str_or_empty(release_data.get("title"))
        rel_artists = _extract_mb_artists(
            release_data.get("artist-credit") or release_data.get("artists") or []
        )
        rel_is_va = _release_has_various_artists(release_data)
        rel_is_comp = _release_is_compilation(release_data)
        primary, sec = _release_types(release_data)
        status = _str_or_empty(release_data.get("status")).casefold()

        before_album = _str_or_empty((before or {}).get("album"))
        has_real_before_album = bool(before_album) and not _is_generic_album_name(before_album)
        album_sim = _similarity2(before_album, rel_title) if (has_real_before_album and rel_title) else 0.0

        before_artist = _str_or_empty(
            (before or {}).get("albumArtist") or (before or {}).get("artist")
        )
        has_real_before_artist = bool(before_artist) and not _is_various_artists(before_artist)
        before_title = _str_or_empty((before or {}).get("title"))

        # Title version qualifier mismatch (e.g. Studio vs Remix / Live / Instrumental).
        if before_title and rec_title:
            conf *= _qualifier_penalty(before_title, rec_title)

        # Penalize Bootleg / Pseudo-Release unless exact MBID/barcode matched.
        if status in ("bootleg", "pseudo-release") and not has_exact_id:
            conf = min(conf * 0.78, 76.0)

        # VA & Compilation discipline when input is not a compilation.
        if not input_is_compilation and not has_exact_id:
            if rel_is_va:
                conf = min(conf * 0.78, 78.0)
            elif rel_is_comp and album_sim < 0.70:
                conf = min(conf * 0.85, 83.0)
            elif (sec & {"live", "remix", "demo"}) and not (
                _extract_version_qualifiers(before_title) | _extract_version_qualifiers(before_album)
            ):
                conf = min(conf * 0.84, 82.0)

        # Artist contradiction discriminator.
        if has_real_before_artist and not has_exact_id:
            if rel_is_va and not input_is_compilation:
                conf *= 0.90  # Additional contradiction penalty on top of VA cap
            elif rel_artists:
                rel_art_sim = _artist_similarity(before_artist, rel_artists)
                rec_art_sim = _artist_similarity(before_artist, rec_artists or []) if rec_artists else 0.0
                if max(rel_art_sim, rec_art_sim) < 0.40:
                    conf *= 0.72

        # Album contradiction discriminator.
        if has_real_before_album and rel_title and not has_exact_id:
            if album_sim >= 0.85:
                conf += 1.5
            elif album_sim < 0.35:
                if rel_is_va or rel_is_comp:
                    conf -= 8.0
                elif primary == "single" and (
                    (before_title and _similarity2(before_title, rel_title) >= 0.75)
                    or (rec_title and _similarity2(rec_title, rel_title) >= 0.75)
                ):
                    conf -= 4.0
                else:
                    conf -= 7.0

    return round(max(0.0, min(99.5, conf)), 2)


def score_metadata_confidence(
    query_title: str,
    query_artist: str,
    cand_title: str,
    cand_artists: list[str],
    actual_dur: float,
    cand_dur: float,
    is_compilation: bool = False,
    is_various_artists: bool = False,
    mb_search_score: int = 0,
    input_is_compilation: bool = False,
    raw_query_artist: str = "",
    *,
    query_album: str = "",
    cand_album: str = "",
    query_year: int = 0,
    cand_year: int = 0,
    cand_primary_type: str = "",
    cand_status: str = "",
    before: dict[str, Any] | None = None,
    release_data: dict[str, Any] | None = None,
    recording_id: str = "",
    recording: dict[str, Any] | None = None,
) -> float:
    """Compute honest Picard-grade confidence (0..100) from identifiers, similarity, discriminators, and release quality."""
    title_sim = _title_similarity(query_title, cand_title) if query_title else 0.0
    artist_sim = (
        _artist_similarity(query_artist, cand_artists, raw_query_artist=raw_query_artist)
        if (query_artist or raw_query_artist)
        else 0.0
    )
    has_dur = bool(actual_dur and cand_dur and actual_dur > 0 and cand_dur > 0)
    dur_sim = _duration_score(actual_dur, cand_dur) if has_dur else 0.5

    has_title = bool((query_title or "").strip())
    has_artist = bool((query_artist or raw_query_artist or "").strip())

    if has_title and has_artist:
        if has_dur:
            base = 0.45 * title_sim + 0.35 * artist_sim + 0.20 * dur_sim
        else:
            base = 0.55 * title_sim + 0.45 * artist_sim
    elif has_title:
        if has_dur:
            base = min(0.85, 0.65 * title_sim + 0.35 * dur_sim)
        else:
            base = 0.72 * title_sim
    elif has_artist:
        base = 0.55 * artist_sim + (0.20 * dur_sim if has_dur else 0.0)
    else:
        return 0.0

    # Tier 2: Duration mismatch + Picard gross length mismatch discriminator.
    if has_dur:
        diff = abs(float(actual_dur) - float(cand_dur))
        if diff > 30.0:
            base -= 0.25
        elif diff > 15.0:
            base -= 0.10
        base *= _gross_length_mismatch_multiplier(actual_dur, cand_dur)

    # Tier 1: Identifier boosts / caps (ISRC, Barcode, Catalog Number, MBIDs).
    _, id_conf_bonus, id_conf_mult, has_exact_id = _score_tier1_identifiers(
        before, release_data, recording_id=recording_id, recording=recording
    )
    base = base * id_conf_mult + (id_conf_bonus / 100.0)

    # Existing Album tag matching & contradiction discriminator.
    eff_query_album = _str_or_empty(query_album or (before or {}).get("album"))
    eff_cand_album = _str_or_empty(
        cand_album or (release_data.get("title") if isinstance(release_data, dict) else "")
    )
    has_real_album = bool(eff_query_album) and not _is_generic_album_name(eff_query_album)
    album_sim = _similarity2(eff_query_album, eff_cand_album) if (has_real_album and eff_cand_album) else 0.0

    if has_real_album and eff_cand_album and not has_exact_id:
        if album_sim >= 0.85:
            base += 0.07
        elif album_sim >= 0.65:
            base += 0.03
        elif album_sim < 0.35:
            if is_various_artists or is_compilation:
                base -= 0.12
            elif cand_primary_type.casefold() == "single":
                base -= 0.04
            else:
                base -= 0.08

    # Artist contradiction discriminator (non-VA query replaced by VA or totally different artist).
    if has_artist and not input_is_compilation and not has_exact_id:
        if is_various_artists:
            base *= 0.82
        elif artist_sim < 0.40 and cand_artists:
            base *= 0.72

    # Release status & compilation penalties.
    eff_status = _str_or_empty(
        cand_status or (release_data.get("status") if isinstance(release_data, dict) else "")
    ).casefold()
    if eff_status in ("bootleg", "pseudo-release") and not has_exact_id:
        base -= 0.15

    if not input_is_compilation and not has_exact_id:
        if is_various_artists:
            base -= 0.14
        elif is_compilation and album_sim < 0.70:
            base -= 0.09
        else:
            base += 0.02

    # Mild date tiebreaker (Picard _DATE_MATCH_FACTORS).
    if query_year and cand_year:
        d_factor = _date_match_score(str(query_year), str(cand_year))
        if d_factor >= 0.95:
            base += 0.015
        elif d_factor >= 0.80:
            base += 0.008

    if mb_search_score >= 95 and title_sim >= 0.8:
        base += 0.02

    return round(max(0.0, min(98.5, base * 100.0)), 2)


def _parse_date_tuple(raw_date: Any) -> tuple[int, int, int]:
    """Parse either a MusicBrainz date string ('YYYY-MM-DD') or AcoustID dict."""
    if isinstance(raw_date, dict):
        y = _int_or_zero(raw_date.get("year"))
        m = _int_or_zero(raw_date.get("month")) or 12
        d = _int_or_zero(raw_date.get("day")) or 31
        if y > 0:
            return (y, m, d)
        return (9999, 12, 31)
    s = _str_or_empty(raw_date)
    if not s:
        return (9999, 12, 31)
    parts = [p for p in re.split(r"[-/.]", s) if p]
    y = _int_or_zero(parts[0]) if len(parts) >= 1 else 0
    if y <= 0:
        return (9999, 12, 31)
    m = _int_or_zero(parts[1]) if len(parts) >= 2 else 12
    d = _int_or_zero(parts[2]) if len(parts) >= 3 else 31
    return (y, m or 12, d or 31)


def _parse_year_from_date(raw_date: Any) -> int:
    y, _, _ = _parse_date_tuple(raw_date)
    return y if 1800 <= y <= 2100 else 0


def _extract_mb_artists(raw_artists: Any) -> list[str]:
    """Extract artist names from either MB WS/2 artist-credit or AcoustID artists lists."""
    out: list[str] = []
    seen: set[str] = set()
    if isinstance(raw_artists, list):
        for entry in raw_artists:
            name = ""
            if isinstance(entry, dict):
                if isinstance(entry.get("artist"), dict):
                    name = _str_or_empty(entry["artist"].get("name")) or _str_or_empty(
                        entry.get("name")
                    )
                else:
                    name = _str_or_empty(entry.get("name"))
            elif isinstance(entry, str):
                name = entry.strip()
            if not name:
                continue
            key = name.casefold()
            if key in seen:
                continue
            seen.add(key)
            out.append(name)
    elif isinstance(raw_artists, str):
        return _split_artist_string(raw_artists)
    return out


def _extract_mb_artist_ids(raw_artists: Any) -> list[str]:
    """Extract MusicBrainz artist MBIDs from MB WS/2 artist-credit or AcoustID artists lists."""
    out: list[str] = []
    seen: set[str] = set()
    if isinstance(raw_artists, list):
        for entry in raw_artists:
            if not isinstance(entry, dict):
                continue
            aid = ""
            if isinstance(entry.get("artist"), dict):
                aid = _str_or_empty(entry["artist"].get("id"))
            if not aid:
                aid = _str_or_empty(entry.get("id"))
            if aid:
                low = aid.lower()
                if low not in seen:
                    seen.add(low)
                    out.append(low)
    return out


def _release_has_various_artists(release: dict[str, Any]) -> bool:
    raw = release.get("artist-credit") or release.get("artists") or []
    for aid in _extract_mb_artist_ids(raw):
        if _is_various_artists("", mbid=aid):
            return True
    for name in _extract_mb_artists(raw):
        if _is_various_artists(name):
            return True
    return False


def _release_types(release: dict[str, Any]) -> tuple[str, set[str]]:
    rg = release.get("release-group") or release.get("release_group") or {}
    primary = _str_or_empty(
        release.get("primary-type")
        or release.get("primary_type")
        or release.get("type")
        or (rg.get("primary-type") if isinstance(rg, dict) else "")
        or (rg.get("type") if isinstance(rg, dict) else "")
    ).casefold()

    raw_sec = (
        release.get("secondary-types")
        or release.get("secondary_types")
        or release.get("secondarytypes")
        or (rg.get("secondary-types") if isinstance(rg, dict) else None)
        or (rg.get("secondarytypes") if isinstance(rg, dict) else None)
        or []
    )
    sec: set[str] = set()
    if isinstance(raw_sec, (list, tuple)):
        for s in raw_sec:
            val = _str_or_empty(s).casefold()
            if val:
                sec.add(val)
    return primary, sec


def _release_is_compilation(release: dict[str, Any]) -> bool:
    primary, sec = _release_types(release)
    if sec & _COMPILATION_SECONDARY_TYPES:
        return True
    if primary in ("compilation", "soundtrack"):
        return True
    if _release_has_various_artists(release):
        return True
    return False


def _release_track_duration_sec(release: dict[str, Any]) -> float:
    dur = release.get("track_duration_sec")
    if dur:
        try:
            return float(dur)
        except (TypeError, ValueError):
            pass
    for medium in release.get("media") or release.get("mediums") or []:
        if not isinstance(medium, dict):
            continue
        for trk in medium.get("tracks") or medium.get("track") or []:
            if not isinstance(trk, dict):
                continue
            length = trk.get("length")
            if length:
                val = float(length)
                return val / 1000.0 if val > 10000 else val
    return 0.0


def _release_media_format_score(release: dict[str, Any]) -> float:
    best = 0.0
    for medium in release.get("media") or release.get("mediums") or []:
        if not isinstance(medium, dict):
            continue
        fmt = _str_or_empty(medium.get("format")).casefold()
        if not fmt:
            continue
        sc = _MEDIA_FORMAT_SCORES.get(fmt, 0.0)
        if sc == 0.0:
            if "cd" in fmt:
                sc = 6.5
            elif "digital" in fmt:
                sc = 7.5
            elif "vinyl" in fmt:
                sc = 2.5
        if sc > best:
            best = sc
    return best


def _release_group_dedup_key(release: dict[str, Any]) -> str:
    rg = release.get("release-group") or release.get("release_group") or {}
    if isinstance(rg, dict):
        rg_id = _str_or_empty(rg.get("id")).lower()
        if rg_id:
            return f"rg:{rg_id}"
    title = _normalize_text(_str_or_empty(release.get("title")))
    primary, _ = _release_types(release)
    if title:
        return f"title:{title}|{primary}"
    return f"rel:{_str_or_empty(release.get('id')).lower()}"


def _rank_mb_release(
    release: dict[str, Any],
    target_duration_sec: float = 0.0,
    prefer_compilation: bool = False,
    *,
    hint_album: str = "",
    hint_artist: str = "",
    hint_title: str = "",
    hint_year: int = 0,
    before: dict[str, Any] | None = None,
) -> tuple[float, int, tuple[int, int, int]]:
    """Compute Picard-grade sort key for ranking candidate MusicBrainz releases (higher is better)."""
    score = 0.0

    # Tier 1: Exact identifier matches (MBIDs, Barcode, Catalog Number, ISRC).
    id_rank_bonus, _, _, _ = _score_tier1_identifiers(before, release)
    score += id_rank_bonus

    # Tier 3: Release status preference.
    status = _str_or_empty(release.get("status")).casefold()
    if status == "official":
        score += 35.0
    elif status == "promotion":
        score += 8.0
    elif status in ("bootleg", "pseudo-release"):
        score -= 40.0
    elif not status:
        # AcoustID release objects omit status; treat neutrally (+15).
        score += 15.0

    # Tier 3: Primary type preference (Album > EP > Single > Broadcast > Other).
    primary, sec = _release_types(release)
    if primary == "album":
        score += 30.0
    elif primary == "ep":
        score += 26.0
    elif primary == "single":
        score += 24.0
    elif primary == "broadcast":
        score += 10.0
    elif primary == "other":
        score += 5.0

    eff_hint_album = _str_or_empty(hint_album or (before or {}).get("album"))
    eff_hint_artist = _str_or_empty(
        hint_artist or (before or {}).get("albumArtist") or (before or {}).get("artist")
    )
    eff_hint_title = _str_or_empty(hint_title or (before or {}).get("title"))
    eff_hint_year = hint_year or _int_or_zero((before or {}).get("year"))

    has_real_album = bool(eff_hint_album) and not _is_generic_album_name(eff_hint_album)
    rel_title = _str_or_empty(release.get("title"))
    album_sim = _similarity2(eff_hint_album, rel_title) if (has_real_album and rel_title) else 0.0

    input_quals = _extract_version_qualifiers(eff_hint_title) | _extract_version_qualifiers(eff_hint_album)
    input_mentions_ost = bool(
        re.search(r"\b(?:soundtrack|ost|original\s+motion\s+picture)\b", eff_hint_album, re.IGNORECASE)
    )

    # Tier 3: Secondary type penalties (unless existing tags indicate them).
    if not prefer_compilation:
        if sec & {"compilation", "dj-mix", "mixtape/street"}:
            score -= 55.0
        elif "soundtrack" in sec and not input_mentions_ost:
            score -= 35.0
        if sec & {"spokenword", "interview", "audio drama"}:
            score -= 50.0
        if "live" in sec and "live" not in input_quals:
            score -= 35.0
        if "remix" in sec and "remix" not in input_quals:
            score -= 35.0
        if "demo" in sec and "demo" not in input_quals:
            score -= 35.0

    # Various Artists penalty (multilingual + canonical MBID).
    rel_is_va = _release_has_various_artists(release)
    if rel_is_va and not prefer_compilation:
        score -= 45.0

    # Tier 2: Hint album & hint artist matching + contradiction discriminators.
    if has_real_album and rel_title:
        if album_sim >= 0.85:
            score += 50.0
        elif album_sim >= 0.65:
            score += 25.0
        elif album_sim < 0.35:
            if primary == "single" and (
                eff_hint_title and _similarity2(eff_hint_title, rel_title) >= 0.75
            ):
                score -= 8.0
            else:
                score -= 18.0

    rel_artists = _extract_mb_artists(
        release.get("artist-credit") or release.get("artists") or []
    )
    if eff_hint_artist and not _is_various_artists(eff_hint_artist) and rel_artists and not rel_is_va:
        art_sim = _artist_similarity(eff_hint_artist, rel_artists)
        if art_sim >= 0.80:
            score += 18.0
        elif art_sim < 0.40:
            score -= 30.0

    # Track count sanity (large VA box sets / compilations).
    track_count = _int_or_zero(release.get("track-count") or release.get("track_count"))
    if track_count == 0:
        for medium in release.get("media") or release.get("mediums") or []:
            if isinstance(medium, dict):
                track_count += _int_or_zero(
                    medium.get("track-count") or medium.get("track_count")
                )
    if not prefer_compilation and track_count >= 30 and album_sim < 0.70:
        score -= 18.0

    # Duration proximity.
    rel_dur = _release_track_duration_sec(release)
    if target_duration_sec > 0 and rel_dur > 0:
        diff = abs(target_duration_sec - rel_dur)
        if diff <= 3.0:
            score += 15.0
        elif diff <= 8.0:
            score += 8.0
        elif diff > 60.0:
            score -= 35.0
        elif diff > 20.0:
            score -= 18.0

    # Tier 3: Media format & country tiebreakers.
    score += _release_media_format_score(release)
    country = _str_or_empty(release.get("country")).upper()
    if country:
        score += _PREFERRED_COUNTRY_SCORES.get(country, 0.5)

    # Date presence + mild year match tiebreaker.
    date_tuple = _parse_date_tuple(release.get("date"))
    has_date = 1 if date_tuple[0] < 9999 else 0
    if has_date:
        score += 5.0
        if eff_hint_year > 0 and (prefer_compilation or (not rel_is_va and not (sec & _COMPILATION_SECONDARY_TYPES))):
            d_factor = _date_match_score(str(eff_hint_year), release.get("date"))
            if d_factor >= 0.95:
                score += 4.0
            elif d_factor >= 0.80:
                score += 2.0

    caa = release.get("cover-art-archive")
    if isinstance(caa, dict):
        if caa.get("front"):
            score += 4.0
        elif caa.get("artwork"):
            score += 2.0

    # Invert date tuple so earlier original release dates rank higher when sorting descending.
    neg_date = (-date_tuple[0], -date_tuple[1], -date_tuple[2])
    return (score, has_date, neg_date)


def select_top_releases(
    releases: list[dict[str, Any]],
    *,
    limit: int = 3,
    target_duration_sec: float = 0.0,
    prefer_compilation: bool = False,
    hint_album: str = "",
    hint_artist: str = "",
    hint_title: str = "",
    hint_year: int = 0,
    before: dict[str, Any] | None = None,
    dedup_by_rg: bool = True,
) -> list[dict[str, Any]]:
    """Rank and return top diverse MusicBrainz releases for a recording."""
    valid = [r for r in (releases or []) if isinstance(r, dict) and _str_or_empty(r.get("id"))]
    if not valid:
        return []
    valid.sort(
        key=lambda r: _rank_mb_release(
            r,
            target_duration_sec=target_duration_sec,
            prefer_compilation=prefer_compilation,
            hint_album=hint_album,
            hint_artist=hint_artist,
            hint_title=hint_title,
            hint_year=hint_year,
            before=before,
        ),
        reverse=True,
    )
    if not dedup_by_rg or limit <= 1:
        return valid[: max(1, limit)]

    out: list[dict[str, Any]] = []
    seen_rg: set[str] = set()
    for rel in valid:
        rg_key = _release_group_dedup_key(rel)
        if rg_key in seen_rg:
            continue
        seen_rg.add(rg_key)
        out.append(rel)
        if len(out) >= limit:
            break
    return out


def select_best_release(
    releases: list[dict[str, Any]],
    target_duration_sec: float = 0.0,
    prefer_compilation: bool = False,
    *,
    hint_album: str = "",
    hint_artist: str = "",
    hint_title: str = "",
    hint_year: int = 0,
    before: dict[str, Any] | None = None,
) -> dict[str, Any] | None:
    """Pick the best official MusicBrainz release for a recording."""
    top = select_top_releases(
        releases,
        limit=1,
        target_duration_sec=target_duration_sec,
        prefer_compilation=prefer_compilation,
        hint_album=hint_album,
        hint_artist=hint_artist,
        hint_title=hint_title,
        hint_year=hint_year,
        before=before,
        dedup_by_rg=False,
    )
    return top[0] if top else None


def filter_candidates(
    candidates: list[dict[str, Any]],
    max_results: int = 5,
) -> list[dict[str, Any]]:
    """Deduplicate, sort, and drop obvious low-confidence garbage candidates."""
    if not candidates:
        return []

    # Deduplicate by (mbReleaseId or id, first track mbRecordingId) keeping highest confidence.
    deduped: dict[tuple[str, str], dict[str, Any]] = {}
    for cand in candidates:
        conf = float(cand.get("confidence", 0.0) or 0.0)
        if conf < GARBAGE_CONFIDENCE_FLOOR:
            continue
        tracks = cand.get("tracks") or []
        rec_id = ""
        rel_id = _str_or_empty(cand.get("id"))
        if len(tracks) == 1 and isinstance(tracks[0], dict):
            after = tracks[0].get("after") or {}
            rec_id = _str_or_empty(after.get("mbRecordingId"))
            if _str_or_empty(after.get("mbReleaseId")):
                rel_id = _str_or_empty(after.get("mbReleaseId"))
        key = (rel_id, rec_id)
        existing = deduped.get(key)
        if existing is None or conf > float(existing.get("confidence", 0.0) or 0.0):
            deduped[key] = cand

    kept = list(deduped.values())
    if not kept:
        return []

    max_conf = max(float(c.get("confidence", 0.0) or 0.0) for c in kept)
    if max_conf >= GARBAGE_CONFIDENCE_STRONG_THRESHOLD:
        kept = [
            c
            for c in kept
            if float(c.get("confidence", 0.0) or 0.0) >= GARBAGE_CONFIDENCE_RELATIVE_FLOOR
        ]

    kept.sort(key=lambda c: float(c.get("confidence", 0.0) or 0.0), reverse=True)
    return kept[:max_results]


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

    tags = {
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
    # Optional Tier-1 identifiers used during Picard-grade matching.
    for tag_key, mf_attr in (
        ("mbReleaseGroupId", "mb_releasegroupid"),
        ("isrc", "isrc"),
        ("barcode", "barcode"),
        ("catalognum", "catalognum"),
        ("label", "label"),
    ):
        val = _str_or_empty(getattr(mf, mf_attr, ""))
        if val:
            tags[tag_key] = val
    return tags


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


def _resolve_acoustid_key(acoustid_key: str) -> str:
    key = _str_or_empty(acoustid_key)
    if key:
        return key
    try:
        import beetsplug.chroma as chroma  # type: ignore[import-not-found]

        chroma_key = _str_or_empty(getattr(chroma, "API_KEY", ""))
        if chroma_key:
            return chroma_key
    except Exception:
        pass
    return DEFAULT_ACOUSTID_API_KEY


def _throttle_acoustid() -> None:
    global _last_acoustid_ts
    now = time.monotonic()
    elapsed = now - _last_acoustid_ts
    if _last_acoustid_ts > 0 and elapsed < ACOUSTID_RATE_LIMIT_SECONDS:
        time.sleep(ACOUSTID_RATE_LIMIT_SECONDS - elapsed)
    _last_acoustid_ts = time.monotonic()


def _throttle_mb() -> None:
    global _last_mb_ts
    now = time.monotonic()
    elapsed = now - _last_mb_ts
    if _last_mb_ts > 0 and elapsed < MB_RATE_LIMIT_SECONDS:
        time.sleep(MB_RATE_LIMIT_SECONDS - elapsed)
    _last_mb_ts = time.monotonic()


def _acoustid_lookup_file(path: str, api_key: str) -> dict[str, Any] | None:
    """Fingerprint path via fpcalc/pyacoustid and query the AcoustID web service."""
    try:
        import acoustid  # type: ignore[import-not-found]
    except Exception as exc:
        print(f"warning: pyacoustid unavailable: {exc}", file=sys.stderr)
        return None

    try:
        duration, fp = acoustid.fingerprint_file(path)
    except Exception as exc:
        print(f"warning: acoustid fingerprint failed for {path}: {exc}", file=sys.stderr)
        return None

    try:
        _throttle_acoustid()
        resp = acoustid.lookup(
            api_key,
            fp,
            duration,
            meta="recordings releasegroups releases tracks compress",
        )
    except Exception as exc:
        print(f"warning: acoustid lookup failed for {path}: {exc}", file=sys.stderr)
        return None

    if not isinstance(resp, dict) or resp.get("status") == "error":
        print(f"warning: acoustid returned error for {path}: {resp}", file=sys.stderr)
        return None

    return {
        "duration": float(duration or 0.0),
        "fingerprint": fp,
        "results": list(resp.get("results") or []),
    }


def _populate_chroma_cache(item: Any, lookup_result: dict[str, Any] | None) -> None:
    """Populate beetsplug.chroma module caches so tag_album/tag_item actually use AcoustID."""
    if not lookup_result:
        return
    try:
        import beetsplug.chroma as chroma  # type: ignore[import-not-found]
    except Exception:
        return

    item_path = getattr(item, "path", None)
    if item_path is None:
        return

    results = sorted(
        lookup_result.get("results") or [],
        key=lambda r: float(r.get("score", 0.0) or 0.0),
        reverse=True,
    )

    rec_ids: list[str] = []
    rel_ids: list[str] = []
    top_acoustid = ""
    for res in results:
        if float(res.get("score", 0.0) or 0.0) < ACOUSTID_MIN_SCORE:
            continue
        if not top_acoustid:
            top_acoustid = _str_or_empty(res.get("id"))
        for rec in res.get("recordings") or []:
            rid = _str_or_empty(rec.get("id"))
            if rid and rid not in rec_ids:
                rec_ids.append(rid)
            for rg in rec.get("releasegroups") or []:
                for rel in rg.get("releases") or []:
                    rel_id = _str_or_empty(rel.get("id"))
                    if rel_id and rel_id not in rel_ids:
                        rel_ids.append(rel_id)

    matches_cache = getattr(chroma, "_matches", None)
    if isinstance(matches_cache, dict) and (rec_ids or rel_ids):
        matches_cache[item_path] = (rec_ids, rel_ids)

    fp_cache = getattr(chroma, "_fingerprints", None)
    if isinstance(fp_cache, dict) and lookup_result.get("fingerprint"):
        fp = lookup_result["fingerprint"]
        if isinstance(fp, bytes):
            fp = fp.decode("ascii", errors="ignore")
        fp_cache[item_path] = fp

    acoustid_cache = getattr(chroma, "_acoustids", None)
    if isinstance(acoustid_cache, dict) and top_acoustid:
        acoustid_cache[item_path] = top_acoustid


def _mb_get_json(endpoint: str, params: dict[str, Any] | None = None) -> dict[str, Any] | None:
    try:
        import requests
    except Exception as exc:
        print(f"warning: requests unavailable for MusicBrainz lookup: {exc}", file=sys.stderr)
        return None

    q = dict(params or {})
    q.setdefault("fmt", "json")
    url = f"{MB_API_BASE}/{endpoint.lstrip('/')}"
    for attempt in range(3):
        try:
            _throttle_mb()
            resp = requests.get(
                url,
                params=q,
                headers={"User-Agent": USER_AGENT, "Accept": "application/json"},
                timeout=MB_HTTP_TIMEOUT_SECONDS,
            )
            if resp.status_code in (429, 503) and attempt < 2:
                time.sleep(1.5 * (attempt + 1))
                continue
            if resp.status_code != 200:
                print(
                    f"warning: MusicBrainz HTTP {resp.status_code} for {endpoint}",
                    file=sys.stderr,
                )
                return None
            data = resp.json()
            return data if isinstance(data, dict) else None
        except Exception as exc:
            if attempt < 2:
                time.sleep(1.0 * (attempt + 1))
                continue
            print(f"warning: MusicBrainz request failed for {endpoint}: {exc}", file=sys.stderr)
            return None
    return None


def _album_info_to_release_dict(album_info: Any) -> dict[str, Any]:
    """Convert a beets AlbumInfo object to a normalized MusicBrainz-like release dict."""
    tracks_list: list[dict[str, Any]] = []
    for trk in getattr(album_info, "tracks", None) or []:
        t_artists = _extract_info_artists(trk)
        length = getattr(trk, "length", 0) or 0
        tracks_list.append(
            {
                "position": _int_or_zero(getattr(trk, "medium_index", 0))
                or _int_or_zero(getattr(trk, "index", 0)),
                "number": str(
                    _int_or_zero(getattr(trk, "medium_index", 0))
                    or _int_or_zero(getattr(trk, "index", 0))
                ),
                "title": _str_or_empty(getattr(trk, "title", "")),
                "length": int(round(float(length) * 1000)) if length else 0,
                "medium": _int_or_zero(getattr(trk, "medium", 0)) or 1,
                "recording": {
                    "id": _str_or_empty(getattr(trk, "track_id", "")),
                    "title": _str_or_empty(getattr(trk, "title", "")),
                    "length": int(round(float(length) * 1000)) if length else 0,
                    "artist-credit": [{"name": a, "artist": {"name": a}} for a in t_artists],
                },
                "artist-credit": [{"name": a, "artist": {"name": a}} for a in t_artists],
            }
        )

    # Group tracks by medium number.
    by_med: dict[int, list[dict[str, Any]]] = {}
    for t in tracks_list:
        by_med.setdefault(t["medium"], []).append(t)

    media_format = _str_or_empty(getattr(album_info, "media", ""))
    media_list: list[dict[str, Any]] = []
    for pos in sorted(by_med.keys()):
        m_tracks = by_med[pos]
        media_list.append(
            {
                "position": pos,
                "format": media_format,
                "track-count": len(m_tracks),
                "tracks": m_tracks,
            }
        )

    a_artists = _extract_info_artists(album_info)
    year = _int_or_zero(getattr(album_info, "year", 0))
    label = _str_or_empty(getattr(album_info, "label", ""))
    return {
        "id": _str_or_empty(getattr(album_info, "album_id", "")),
        "title": _str_or_empty(getattr(album_info, "album", "")),
        "status": _str_or_empty(getattr(album_info, "albumstatus", "")) or "Official",
        "country": _str_or_empty(getattr(album_info, "country", "")),
        "date": str(year) if year > 0 else "",
        "artist-credit": [{"name": a, "artist": {"name": a}} for a in a_artists],
        "label-info": [{"label": {"name": label}}] if label else [],
        "release-group": {
            "primary-type": _str_or_empty(getattr(album_info, "albumtype", "")),
            "secondary-types": list(getattr(album_info, "albumtypes", None) or []),
        },
        "media": media_list,
    }


def _fetch_mb_release(
    release_id: str,
    release_cache: dict[str, dict[str, Any] | None],
) -> dict[str, Any] | None:
    rel_id = _str_or_empty(release_id)
    if not rel_id or not _UUID_RE.match(rel_id):
        return None
    if rel_id in release_cache:
        return release_cache[rel_id]

    data = _mb_get_json(
        f"release/{rel_id}",
        params={"inc": "recordings+artists+labels+release-groups+isrcs"},
    )
    if data:
        release_cache[rel_id] = data
        return data

    # Fallback: try beets' MusicBrainz plugin album_for_id if loaded.
    try:
        from beets import plugins

        for plug in plugins.find_plugins():
            fn = getattr(plug, "album_for_id", None)
            if callable(fn):
                info = fn(rel_id)
                if info is not None:
                    converted = _album_info_to_release_dict(info)
                    release_cache[rel_id] = converted
                    return converted
    except Exception:
        pass

    release_cache[rel_id] = None
    return None


def _fetch_mb_recording(recording_id: str) -> dict[str, Any] | None:
    rec_id = _str_or_empty(recording_id)
    if not rec_id or not _UUID_RE.match(rec_id):
        return None
    return _mb_get_json(
        f"recording/{rec_id}",
        params={"inc": "artists+releases+release-groups+media+isrcs"},
    )


def _escape_lucene_phrase(text: str) -> str:
    return (text or "").replace("\\", "\\\\").replace('"', '\\"').strip()


def _has_alnum_or_cjk(text: str) -> bool:
    for ch in unicodedata.normalize("NFKC", text or ""):
        if ch.isalnum():
            return True
    return False


def _search_mb_recordings(
    title: str,
    artist: str,
    album: str = "",
    isrc: str = "",
) -> list[dict[str, Any]]:
    """Search MusicBrainz WS/2 recordings using ISRC, album-targeted, and fallback Lucene queries."""
    clean_title = _escape_lucene_phrase(title)
    clean_artist = _escape_lucene_phrase(unicodedata.normalize("NFKC", artist or ""))
    clean_album = _escape_lucene_phrase(album) if album and not _is_generic_album_name(album) else ""
    clean_isrc = _normalize_identifier(isrc)
    if not clean_title and not clean_isrc:
        return []

    recordings: list[dict[str, Any]] = []
    seen_ids: set[str] = set()

    def run_query(q: str, limit: int = 10) -> None:
        data = _mb_get_json("recording", params={"query": q, "limit": limit})
        if not data:
            return
        for rec in data.get("recordings") or []:
            rid = _str_or_empty(rec.get("id"))
            if rid and rid not in seen_ids:
                seen_ids.add(rid)
                recordings.append(rec)

    # 1. Tier-1 ISRC query when present in existing tags.
    if clean_isrc:
        run_query(f"isrc:{clean_isrc}", limit=10)

    # 2. Album-targeted query when existing Album tag is non-empty and non-generic.
    if clean_title and clean_album:
        if clean_artist and _has_alnum_or_cjk(clean_artist):
            run_query(
                f'recording:"{clean_title}" AND artist:"{clean_artist}" AND release:"{clean_album}"',
                limit=10,
            )
        else:
            run_query(f'recording:"{clean_title}" AND release:"{clean_album}"', limit=10)

    # 3. Standard recording + artist query.
    if clean_title and clean_artist and _has_alnum_or_cjk(clean_artist) and len(recordings) < 5:
        run_query(f'recording:"{clean_title}" AND artist:"{clean_artist}"', limit=10)

    # 4. If artist is punctuation-only (e.g. "¿?" for "¿?shimon") or strict queries
    # yielded too few results, also query by recording title alone.
    if clean_title and len(recordings) < 2:
        run_query(f'recording:"{clean_title}"', limit=10)

    return recordings


def _extract_acoustid_releases(rec: dict[str, Any]) -> list[dict[str, Any]]:
    """Flatten AcoustID releasegroups -> releases into uniform release dicts for ranking.

    Preserves compilation / VA signals: never copies rec['artists'] onto releases
    belonging to Compilation / Soundtrack / DJ-mix / Mixtape release groups or when
    the release-group artist is unknown.
    """
    releases_out: list[dict[str, Any]] = []
    for rg in rec.get("releasegroups") or []:
        if not isinstance(rg, dict):
            continue
        rg_id = _str_or_empty(rg.get("id"))
        rg_type = _str_or_empty(rg.get("type"))
        rg_sec = list(rg.get("secondarytypes") or [])
        rg_sec_lower = {_str_or_empty(s).casefold() for s in rg_sec if _str_or_empty(s)}
        is_comp_rg = bool(rg_sec_lower & _COMPILATION_SECONDARY_TYPES) or (
            rg_type.casefold() in ("compilation", "soundtrack")
        )
        rg_artists = rg.get("artists") or ([] if is_comp_rg else (rec.get("artists") or []))
        rg_title = _str_or_empty(rg.get("title"))

        for rel in rg.get("releases") or []:
            if not isinstance(rel, dict):
                continue
            rel_id = _str_or_empty(rel.get("id"))
            if not rel_id:
                continue
            entry = dict(rel)
            entry.setdefault("title", rg_title)
            if not entry.get("artists") and rg_artists:
                entry["artists"] = rg_artists
            rg_dict: dict[str, Any] = {
                "primary-type": rg_type,
                "secondary-types": rg_sec,
            }
            if rg_id:
                rg_dict["id"] = rg_id
            entry["release-group"] = rg_dict
            if rec.get("duration") and not entry.get("track_duration_sec"):
                entry["track_duration_sec"] = float(rec["duration"])
            releases_out.append(entry)
    return releases_out


def _find_track_in_release(
    release_data: dict[str, Any],
    recording_id: str,
    fallback_title: str = "",
) -> tuple[int, int, int, int, str, float, str, list[str]]:
    """Locate track position/totals/media/duration inside a MusicBrainz or AcoustID release dict.

    Returns (track_num, track_total, disc_num, disc_total, media_fmt, track_dur_sec, track_title, track_artists).
    """
    media_list = release_data.get("media") or release_data.get("mediums") or []
    disc_total = len(media_list) or _int_or_zero(release_data.get("medium_count")) or 1
    norm_fallback = _normalize_text(fallback_title)

    best_match: tuple[int, int, int, int, str, float, str, list[str]] | None = None
    first_track_fallback: tuple[int, int, int, int, str, float, str, list[str]] | None = None

    for m_idx, medium in enumerate(media_list):
        if not isinstance(medium, dict):
            continue
        disc_num = _int_or_zero(medium.get("position")) or (m_idx + 1)
        m_fmt = _str_or_empty(medium.get("format"))
        tracks = medium.get("tracks") or medium.get("track") or []
        m_track_total = _int_or_zero(medium.get("track-count") or medium.get("track_count")) or len(tracks)

        for t_idx, trk in enumerate(tracks):
            if not isinstance(trk, dict):
                continue
            t_pos = _int_or_zero(trk.get("position") or trk.get("number")) or (t_idx + 1)
            rec_obj = trk.get("recording") if isinstance(trk.get("recording"), dict) else {}
            t_rec_id = _str_or_empty(rec_obj.get("id"))
            t_title = _str_or_empty(trk.get("title")) or _str_or_empty(rec_obj.get("title"))
            t_artists = _extract_mb_artists(
                trk.get("artist-credit")
                or trk.get("artists")
                or rec_obj.get("artist-credit")
                or []
            )
            raw_len = trk.get("length") or rec_obj.get("length") or 0
            t_dur = 0.0
            if raw_len:
                val = float(raw_len)
                t_dur = val / 1000.0 if val > 10000 else val

            info_tuple = (
                t_pos,
                m_track_total,
                disc_num,
                disc_total,
                m_fmt,
                t_dur,
                t_title,
                t_artists,
            )
            if first_track_fallback is None:
                first_track_fallback = info_tuple

            if recording_id and t_rec_id == recording_id:
                return info_tuple
            if norm_fallback and t_title and _normalize_text(t_title) == norm_fallback:
                best_match = info_tuple

    if best_match is not None:
        return best_match
    if first_track_fallback is not None:
        return first_track_fallback

    t_total = _int_or_zero(release_data.get("track-count") or release_data.get("track_count"))
    return (1 if t_total == 1 else 0, t_total, 1, disc_total, "", 0.0, fallback_title, [])


def _extract_release_label(release_data: dict[str, Any]) -> str:
    if _str_or_empty(release_data.get("label")):
        return _str_or_empty(release_data.get("label"))
    for li in release_data.get("label-info") or []:
        if isinstance(li, dict):
            lbl = li.get("label")
            if isinstance(lbl, dict) and _str_or_empty(lbl.get("name")):
                return _str_or_empty(lbl.get("name"))
    return ""


def _extract_release_catalognum(release_data: dict[str, Any]) -> str:
    raw = _str_or_empty(release_data.get("catalognum") or release_data.get("catalog-number"))
    if raw:
        return raw
    for li in release_data.get("label-info") or []:
        if isinstance(li, dict):
            cn = _str_or_empty(li.get("catalog-number"))
            if cn:
                return cn
    return ""


def _extract_release_group_id(release_data: dict[str, Any]) -> str:
    rg = release_data.get("release-group") or release_data.get("release_group") or {}
    if isinstance(rg, dict):
        return _str_or_empty(rg.get("id"))
    return ""


def _extract_track_isrc_from_release(
    release_data: dict[str, Any],
    recording_id: str,
    recording: dict[str, Any] | None = None,
) -> str:
    if isinstance(recording, dict):
        for raw in recording.get("isrcs") or []:
            val = _str_or_empty(raw)
            if val:
                return val
    for medium in release_data.get("media") or release_data.get("mediums") or []:
        if not isinstance(medium, dict):
            continue
        for trk in medium.get("tracks") or medium.get("track") or []:
            if not isinstance(trk, dict):
                continue
            rec_obj = trk.get("recording") if isinstance(trk.get("recording"), dict) else {}
            if recording_id and _str_or_empty(rec_obj.get("id")) != recording_id:
                continue
            for raw in rec_obj.get("isrcs") or trk.get("isrcs") or []:
                val = _str_or_empty(raw)
                if val:
                    return val
    return ""


def _attach_tier1_tags(
    after: dict[str, Any],
    before: dict[str, Any],
    *,
    mb_release_group_id: str = "",
    isrc: str = "",
    barcode: str = "",
    catalognum: str = "",
    label: str = "",
) -> None:
    for key, val in (
        ("mbReleaseGroupId", mb_release_group_id or _str_or_empty(before.get("mbReleaseGroupId"))),
        ("isrc", isrc or _str_or_empty(before.get("isrc"))),
        ("barcode", barcode or _str_or_empty(before.get("barcode"))),
        ("catalognum", catalognum or _str_or_empty(before.get("catalognum") or before.get("catalogNumber"))),
        ("label", label or _str_or_empty(before.get("label"))),
    ):
        if val:
            after[key] = val


def _build_candidate_from_mb_release(
    before: dict[str, Any],
    release_data: dict[str, Any] | None,
    recording_id: str,
    rec_title: str,
    rec_artists: list[str],
    rec_dur_sec: float,
    confidence: float,
    data_source: str,
    singleton_template: str,
    recording: dict[str, Any] | None = None,
) -> dict[str, Any]:
    rel = release_data or {}
    rel_id = _str_or_empty(rel.get("id"))
    album_title = _str_or_empty(rel.get("title")) or rec_title
    album_artists = _extract_mb_artists(
        rel.get("artist-credit") or rel.get("artists") or []
    )

    track_num, track_total, disc_num, disc_total, media_fmt, trk_dur, trk_title, trk_artists = (
        _find_track_in_release(rel, recording_id, fallback_title=rec_title)
        if rel
        else (1, 1, 1, 1, "", rec_dur_sec, rec_title, rec_artists)
    )

    title = trk_title or rec_title or before.get("title", "")
    artists = (
        rec_artists
        or trk_artists
        or album_artists
        or _normalize_artists(before.get("artists"), before.get("artist", ""))
    )
    if not album_artists:
        album_artists = list(artists)

    year = _parse_year_from_date(rel.get("date")) or before.get("year", 0)
    country = _str_or_empty(rel.get("country"))
    label = _extract_release_label(rel)
    rg_id = _extract_release_group_id(rel)
    barcode = _str_or_empty(rel.get("barcode"))
    catalognum = _extract_release_catalognum(rel)
    isrc = _extract_track_isrc_from_release(rel, recording_id, recording=recording)

    after = {
        "path": before.get("path", ""),
        "filename": before.get("filename", ""),
        "title": title,
        "artist": _join_artists(artists),
        "artists": artists,
        "album": album_title or before.get("album", ""),
        "albumArtist": _join_artists(album_artists),
        "albumArtists": album_artists,
        "genre": before.get("genre", ""),
        "year": year,
        "track": track_num or before.get("track", 0),
        "trackTotal": track_total or before.get("trackTotal", 0),
        "disc": disc_num or before.get("disc", 0) or 1,
        "discTotal": disc_total or before.get("discTotal", 0) or 1,
        "duration": before.get("duration", 0) or _int_or_zero(round(trk_dur or rec_dur_sec)),
        "format": before.get("format", ""),
        "mbRecordingId": recording_id or before.get("mbRecordingId", ""),
        "mbReleaseId": rel_id or before.get("mbReleaseId", ""),
    }
    _attach_tier1_tags(
        after,
        before,
        mb_release_group_id=rg_id,
        isrc=isrc,
        barcode=barcode,
        catalognum=catalognum,
        label=label,
    )

    dist = round(max(0.0, min(1.0, 1.0 - (confidence / 100.0))), 4)
    ext = os.path.splitext(before.get("path", ""))[1]
    dest_rel = render_path(singleton_template, after, ext)
    cand_id = rel_id or recording_id or "singleton-1"

    return {
        "id": cand_id,
        "dataSource": data_source,
        "album": after["album"],
        "artist": after["artist"],
        "year": after["year"],
        "country": country,
        "media": media_fmt,
        "label": label,
        "trackCount": track_total or 1,
        "confidence": round(confidence, 2),
        "distance": dist,
        "coverUrl": _cover_url_for_release(rel_id),
        "tracks": [
            {
                "sourcePath": before.get("path", ""),
                "before": before,
                "after": after,
                "destPath": dest_rel,
                "distance": dist,
            }
        ],
    }


def _resolve_acoustid_singleton_candidates(
    before: dict[str, Any],
    lookup_result: dict[str, Any] | None,
    singleton_template: str,
    release_cache: dict[str, dict[str, Any] | None],
) -> list[dict[str, Any]]:
    if not lookup_result:
        return []

    actual_dur = float(before.get("duration") or lookup_result.get("duration") or 0.0)
    input_is_comp = _input_is_compilation(before)
    hint_album = _str_or_empty(before.get("album"))
    hint_artist = _str_or_empty(before.get("albumArtist") or before.get("artist"))
    hint_title = _str_or_empty(before.get("title"))
    hint_year = _int_or_zero(before.get("year"))

    results = sorted(
        lookup_result.get("results") or [],
        key=lambda r: float(r.get("score", 0.0) or 0.0),
        reverse=True,
    )

    # Collect up to 40 distinct recordings with score >= ACOUSTID_MIN_SCORE (in-memory, zero extra HTTP).
    rec_entries: list[tuple[float, dict[str, Any]]] = []
    seen_recs: set[str] = set()
    for res in results:
        score = float(res.get("score", 0.0) or 0.0)
        if score < ACOUSTID_MIN_SCORE:
            continue
        for rec in res.get("recordings") or []:
            if not isinstance(rec, dict):
                continue
            rid = _str_or_empty(rec.get("id"))
            if not rid or rid in seen_recs:
                continue
            seen_recs.add(rid)
            rec_entries.append((score, rec))
            if len(rec_entries) >= 40:
                break
        if len(rec_entries) >= 40:
            break

    if not rec_entries:
        return []

    # Expand ALL (recording, release) pairs in memory and pre-rank them with Picard-grade scoring.
    expanded_pairs: list[
        tuple[
            tuple[float, int, tuple[int, int, int]],
            float,
            dict[str, Any],
            dict[str, Any] | None,
        ]
    ] = []
    no_rel_recs: list[tuple[float, dict[str, Any]]] = []

    for score, rec in rec_entries:
        rec_title = _str_or_empty(rec.get("title"))
        rec_artists = _extract_mb_artists(rec.get("artists") or [])
        rel_pool = _extract_acoustid_releases(rec)
        if not rel_pool:
            no_rel_recs.append((score, rec))
            continue

        # Recording-level bonuses/penalties (title qualifier & artist alignment).
        rec_adj = score * 60.0
        if hint_title and rec_title:
            rec_adj += (_qualifier_penalty(hint_title, rec_title) - 1.0) * 60.0
        if hint_artist and not _is_various_artists(hint_artist) and rec_artists:
            art_sim = _artist_similarity(hint_artist, rec_artists)
            if art_sim >= 0.80:
                rec_adj += 10.0
            elif art_sim < 0.40:
                rec_adj -= 20.0

        for rel in rel_pool:
            r_score, has_date, neg_date = _rank_mb_release(
                rel,
                target_duration_sec=actual_dur,
                prefer_compilation=input_is_comp,
                hint_album=hint_album,
                hint_artist=hint_artist,
                hint_title=hint_title or rec_title,
                hint_year=hint_year,
                before=before,
            )
            expanded_pairs.append(((r_score + rec_adj, has_date, neg_date), score, rec, rel))

    # If AcoustID omitted releases on top recordings and we have very few pairs, fetch MB recordings
    # for up to 3 top release-less recordings.
    if len(expanded_pairs) < 6 and no_rel_recs:
        for score, rec in no_rel_recs[:3]:
            rec_id = _str_or_empty(rec.get("id"))
            mb_rec = _fetch_mb_recording(rec_id)
            merged_rec = dict(rec)
            rel_pool: list[dict[str, Any]] = []
            if mb_rec:
                if not merged_rec.get("title"):
                    merged_rec["title"] = _str_or_empty(mb_rec.get("title"))
                if not merged_rec.get("artists"):
                    merged_rec["artists"] = mb_rec.get("artist-credit") or []
                if not merged_rec.get("duration") and mb_rec.get("length"):
                    merged_rec["duration"] = float(mb_rec["length"]) / 1000.0
                rel_pool = list(mb_rec.get("releases") or [])
            if rel_pool:
                for rel in rel_pool:
                    r_score, has_date, neg_date = _rank_mb_release(
                        rel,
                        target_duration_sec=actual_dur,
                        prefer_compilation=input_is_comp,
                        hint_album=hint_album,
                        hint_artist=hint_artist,
                        hint_title=hint_title or _str_or_empty(merged_rec.get("title")),
                        hint_year=hint_year,
                        before=before,
                    )
                    expanded_pairs.append(
                        ((r_score + score * 60.0, has_date, neg_date), score, merged_rec, rel)
                    )
            else:
                expanded_pairs.append(
                    ((score * 60.0 - 20.0, 0, (-9999, -12, -31)), score, merged_rec, None)
                )

    expanded_pairs.sort(key=lambda x: x[0], reverse=True)

    # Deduplicate by release-group so we surface diverse top candidates (e.g. Studio Album #1, Single #2)
    # and only call _fetch_mb_release on the top 6 ranked pairs.
    top_pairs: list[tuple[float, dict[str, Any], dict[str, Any] | None]] = []
    seen_rg: set[str] = set()
    for _, score, rec, rel in expanded_pairs:
        if rel is not None:
            rg_key = _release_group_dedup_key(rel)
            if rg_key in seen_rg:
                continue
            seen_rg.add(rg_key)
        else:
            rg_key = f"rec:{_str_or_empty(rec.get('id')).lower()}"
            if rg_key in seen_rg:
                continue
            seen_rg.add(rg_key)
        top_pairs.append((score, rec, rel))
        if len(top_pairs) >= 6:
            break

    candidates: list[dict[str, Any]] = []
    for score, rec, best_rel in top_pairs:
        rec_id = _str_or_empty(rec.get("id"))
        rec_title = _str_or_empty(rec.get("title"))
        rec_artists = _extract_mb_artists(rec.get("artists") or rec.get("artist-credit") or [])
        rec_dur = float(rec.get("duration") or 0.0)

        enriched_rel = best_rel
        if best_rel and _str_or_empty(best_rel.get("id")):
            mb_full = _fetch_mb_release(best_rel["id"], release_cache)
            if mb_full:
                if not mb_full.get("release-group") and best_rel.get("release-group"):
                    mb_full["release-group"] = best_rel["release-group"]
                enriched_rel = mb_full

        matched_dur = rec_dur
        if enriched_rel:
            _, _, _, _, _, trk_dur, _, _ = _find_track_in_release(
                enriched_rel, rec_id, fallback_title=rec_title
            )
            if trk_dur > 0:
                matched_dur = trk_dur

        conf = score_acoustid_confidence(
            acoustid_score=score,
            actual_dur=actual_dur,
            matched_dur=matched_dur,
            has_release=bool(enriched_rel),
            before=before,
            release_data=enriched_rel,
            rec_title=rec_title,
            rec_artists=rec_artists,
            recording_id=rec_id,
            recording=rec,
            input_is_compilation=input_is_comp,
        )
        candidates.append(
            _build_candidate_from_mb_release(
                before=before,
                release_data=enriched_rel,
                recording_id=rec_id,
                rec_title=rec_title,
                rec_artists=rec_artists,
                rec_dur_sec=matched_dur,
                confidence=conf,
                data_source="AcoustID / MusicBrainz",
                singleton_template=singleton_template,
                recording=rec,
            )
        )

    candidates.sort(key=lambda c: float(c.get("confidence", 0.0) or 0.0), reverse=True)
    return candidates


def _identify_singleton_from_metadata(
    before: dict[str, Any],
    item: Any,
    tag_item_fn: Any,
    singleton_template: str,
    release_cache: dict[str, dict[str, Any] | None],
) -> list[dict[str, Any]]:
    """Identify a singleton using embedded tags or filename hints via MusicBrainz WS/2 and beets."""
    candidates: list[dict[str, Any]] = []
    actual_dur = float(before.get("duration") or 0.0)
    input_is_comp = _input_is_compilation(before)
    hint_album = _str_or_empty(before.get("album"))
    hint_artist_tag = _str_or_empty(before.get("albumArtist") or before.get("artist"))
    hint_year = _int_or_zero(before.get("year"))
    hint_isrc = _str_or_empty(before.get("isrc"))

    # Build ordered query hints: embedded tags first (if present), then filename hints.
    hints: list[dict[str, str]] = []
    tag_title = _str_or_empty(before.get("title", ""))
    tag_artist = _str_or_empty(before.get("artist", ""))
    if tag_title or hint_isrc:
        base_a, _ = _strip_feat(tag_artist)
        hints.append(
            {
                "artist": base_a or tag_artist,
                "title": tag_title,
                "raw_artist": tag_artist,
                "album": hint_album,
                "isrc": hint_isrc,
                "source": "tags",
            }
        )
    fn_hints = parse_filename_hints(before.get("filename") or before.get("path", ""))
    if not tag_title or not tag_artist:
        for h in fn_hints:
            hints.append(dict(h, source="filename"))
    elif fn_hints:
        # Keep primary filename hint as fallback if embedded tags are sparse/romanized.
        hints.append(dict(fn_hints[0], source="filename"))

    # Deduplicate hints by normalized (artist, title).
    unique_hints: list[dict[str, str]] = []
    seen_h: set[tuple[str, str, str]] = set()
    for h in hints:
        key = (
            _normalize_text(h.get("artist", "")),
            _normalize_text(h.get("title", "")),
            _normalize_identifier(h.get("isrc", "")),
        )
        if not key[1] and not key[2]:
            continue
        if key in seen_h:
            continue
        seen_h.add(key)
        unique_hints.append(h)

    # 1. Direct MusicBrainz WS/2 recording search + release enrichment.
    scored_pairs: list[tuple[float, dict[str, Any], dict[str, Any] | None, dict[str, str]]] = []
    seen_rec_ids: set[str] = set()

    for hint in unique_hints[:2]:
        recs = _search_mb_recordings(
            hint.get("title", ""),
            hint.get("artist", ""),
            album=hint.get("album", ""),
            isrc=hint.get("isrc", ""),
        )
        for rec in recs:
            rid = _str_or_empty(rec.get("id"))
            if not rid or rid in seen_rec_ids:
                continue
            seen_rec_ids.add(rid)

            rec_title = _str_or_empty(rec.get("title"))
            rec_artists = _extract_mb_artists(rec.get("artist-credit") or [])
            rec_dur = float(rec.get("length") or 0.0) / 1000.0 if rec.get("length") else 0.0
            releases = list(rec.get("releases") or [])
            top_rels = select_top_releases(
                releases,
                limit=2,
                target_duration_sec=actual_dur,
                prefer_compilation=input_is_comp,
                hint_album=hint_album,
                hint_artist=hint_artist_tag or hint.get("artist", ""),
                hint_title=hint.get("title", "") or rec_title,
                hint_year=hint_year,
                before=before,
            )
            rel_list: list[dict[str, Any] | None] = list(top_rels) if top_rels else [None]

            for best_rel in rel_list:
                rel_is_comp = _release_is_compilation(best_rel) if best_rel else False
                rel_is_va = _release_has_various_artists(best_rel) if best_rel else False
                rel_primary, _ = _release_types(best_rel) if best_rel else ("", set())
                rel_status = _str_or_empty(best_rel.get("status")) if best_rel else ""
                rel_title = _str_or_empty(best_rel.get("title")) if best_rel else ""
                rel_year = _parse_year_from_date(best_rel.get("date")) if best_rel else 0

                conf = score_metadata_confidence(
                    query_title=hint.get("title", ""),
                    query_artist=hint.get("artist", ""),
                    cand_title=rec_title,
                    cand_artists=rec_artists,
                    actual_dur=actual_dur,
                    cand_dur=rec_dur,
                    is_compilation=rel_is_comp,
                    is_various_artists=rel_is_va,
                    mb_search_score=_int_or_zero(rec.get("score")),
                    input_is_compilation=input_is_comp,
                    raw_query_artist=hint.get("raw_artist", ""),
                    query_album=hint_album,
                    cand_album=rel_title,
                    query_year=hint_year,
                    cand_year=rel_year,
                    cand_primary_type=rel_primary,
                    cand_status=rel_status,
                    before=before,
                    release_data=best_rel,
                    recording_id=rid,
                    recording=rec,
                )
                if conf >= GARBAGE_CONFIDENCE_FLOOR:
                    scored_pairs.append((conf, rec, best_rel, hint))

        # Stop querying swapped/secondary hints once we already have a strong non-compilation match.
        if any(
            s[0] >= 80.0 and (input_is_comp or not (s[2] and _release_is_compilation(s[2])))
            for s in scored_pairs
        ):
            break

    scored_pairs.sort(key=lambda x: x[0], reverse=True)
    seen_out_rg: set[str] = set()
    fetched_count = 0
    for conf, rec, best_rel, hint in scored_pairs:
        if fetched_count >= 4:
            break
        rg_key = (
            _release_group_dedup_key(best_rel)
            if best_rel is not None
            else f"rec:{_str_or_empty(rec.get('id')).lower()}"
        )
        if rg_key in seen_out_rg:
            continue
        seen_out_rg.add(rg_key)
        fetched_count += 1

        rid = _str_or_empty(rec.get("id"))
        rec_title = _str_or_empty(rec.get("title"))
        rec_artists = _extract_mb_artists(rec.get("artist-credit") or [])
        rec_dur = float(rec.get("length") or 0.0) / 1000.0 if rec.get("length") else 0.0

        enriched_rel = best_rel
        if best_rel and _str_or_empty(best_rel.get("id")):
            full_rel = _fetch_mb_release(best_rel["id"], release_cache)
            if full_rel:
                if not full_rel.get("release-group") and best_rel.get("release-group"):
                    full_rel["release-group"] = best_rel["release-group"]
                enriched_rel = full_rel

        candidates.append(
            _build_candidate_from_mb_release(
                before=before,
                release_data=enriched_rel,
                recording_id=rid,
                rec_title=rec_title,
                rec_artists=rec_artists,
                rec_dur_sec=rec_dur,
                confidence=conf,
                data_source="MusicBrainz",
                singleton_template=singleton_template,
                recording=rec,
            )
        )

    # 2. Run beets tag_item with temporary in-memory hint fields when embedded tags are blank
    # (NEVER mutating `before` or saving to disk), and enrich with best MusicBrainz release.
    primary_hint = unique_hints[0] if unique_hints else None
    orig_item_title = getattr(item, "title", "")
    orig_item_artist = getattr(item, "artist", "")
    used_temp_hints = False
    try:
        if primary_hint and not _str_or_empty(orig_item_title) and primary_hint.get("title"):
            item.title = primary_hint.get("title", "")
            used_temp_hints = True
        if primary_hint and not _str_or_empty(orig_item_artist) and primary_hint.get("artist"):
            item.artist = primary_hint.get("artist", "")
            used_temp_hints = True

        res = _call_tag_item(tag_item_fn, item)
        raw_candidates = _extract_candidates(res)
    except Exception as exc:
        print(f"warning: beets tag_item failed: {exc}", file=sys.stderr)
        raw_candidates = []
    finally:
        if used_temp_hints:
            try:
                item.title = orig_item_title
                item.artist = orig_item_artist
            except Exception:
                pass

    ext = os.path.splitext(before.get("path", ""))[1]
    for idx, match in enumerate(raw_candidates[:12]):
        dist = _distance_to_float(getattr(match, "distance", 1.0))
        info = getattr(match, "info", match)
        after = _track_info_to_tags(info, before, album_info=None)
        mb_rec_id = after.get("mbRecordingId", "")
        mb_release_id = after.get("mbReleaseId", "")
        country = _str_or_empty(getattr(info, "country", ""))
        media_fmt = _str_or_empty(getattr(info, "media", ""))
        label = _str_or_empty(getattr(info, "label", ""))
        track_count = 1
        conf = _confidence_from_distance(dist)

        # Enrich singleton matches that lack album/release/cover art via MusicBrainz.
        if mb_rec_id and (not after.get("album") or not mb_release_id):
            mb_rec = _fetch_mb_recording(mb_rec_id)
            if mb_rec:
                best_rel = select_best_release(
                    list(mb_rec.get("releases") or []),
                    target_duration_sec=actual_dur,
                    prefer_compilation=input_is_comp,
                    hint_album=hint_album,
                    hint_artist=hint_artist_tag,
                    hint_title=after.get("title", ""),
                    hint_year=hint_year,
                    before=before,
                )
                if best_rel and _str_or_empty(best_rel.get("id")):
                    full_rel = _fetch_mb_release(best_rel["id"], release_cache) or best_rel
                    enriched = _build_candidate_from_mb_release(
                        before=before,
                        release_data=full_rel,
                        recording_id=mb_rec_id,
                        rec_title=after.get("title", ""),
                        rec_artists=after.get("artists") or [],
                        rec_dur_sec=float(getattr(info, "length", 0) or 0.0),
                        confidence=conf,
                        data_source=_str_or_empty(getattr(info, "data_source", "")) or "MusicBrainz",
                        singleton_template=singleton_template,
                        recording=mb_rec,
                    )
                    candidates.append(enriched)
                    continue

        # Re-score honestly if beets had to match from temporary hints.
        if used_temp_hints and primary_hint:
            cand_dur = float(getattr(info, "length", 0) or 0.0)
            honest_conf = score_metadata_confidence(
                query_title=primary_hint.get("title", ""),
                query_artist=primary_hint.get("artist", ""),
                cand_title=after.get("title", ""),
                cand_artists=after.get("artists") or [],
                actual_dur=actual_dur,
                cand_dur=cand_dur,
                input_is_compilation=input_is_comp,
                raw_query_artist=primary_hint.get("raw_artist", ""),
                query_album=hint_album,
                cand_album=after.get("album", ""),
                query_year=hint_year,
                cand_year=after.get("year", 0),
                before=before,
            )
            conf = min(conf, honest_conf) if conf > 0 else honest_conf
            dist = round(max(0.0, min(1.0, 1.0 - conf / 100.0)), 4)

        cand_id = mb_release_id or mb_rec_id or f"singleton-{idx + 1}"
        dest_rel = render_path(singleton_template, after, ext)
        candidates.append(
            {
                "id": cand_id,
                "dataSource": _str_or_empty(getattr(info, "data_source", "")) or "MusicBrainz",
                "album": after.get("album", ""),
                "artist": after.get("artist", ""),
                "year": after.get("year", 0),
                "country": country,
                "media": media_fmt,
                "label": label,
                "trackCount": track_count,
                "confidence": round(conf, 2),
                "distance": round(dist, 4),
                "coverUrl": _cover_url_for_release(mb_release_id),
                "tracks": [
                    {
                        "sourcePath": before.get("path", ""),
                        "before": before,
                        "after": after,
                        "destPath": dest_rel,
                        "distance": round(dist, 4),
                    }
                ],
            }
        )

    return candidates


def _track_info_to_tags(
    info: Any,
    before: dict[str, Any],
    album_info: Any | None = None,
) -> dict[str, Any]:
    album = ""
    album_artists: list[str] = []
    year = 0
    mb_release_id = ""
    mb_release_group_id = ""
    barcode = ""
    catalognum = ""
    label = ""
    genre = before.get("genre", "")
    track_total = before.get("trackTotal", 0)
    disc_total = before.get("discTotal", 0)

    disc_num = _int_or_zero(getattr(info, "medium", 0)) or before.get("disc", 0) or 1

    if album_info is not None:
        album = _str_or_empty(getattr(album_info, "album", ""))
        album_artists = _extract_info_artists(album_info)
        year = _int_or_zero(getattr(album_info, "year", 0))
        mb_release_id = _str_or_empty(getattr(album_info, "album_id", ""))
        mb_release_group_id = _str_or_empty(getattr(album_info, "releasegroup_id", ""))
        barcode = _str_or_empty(getattr(album_info, "barcode", ""))
        catalognum = _str_or_empty(getattr(album_info, "catalognum", ""))
        label = _str_or_empty(getattr(album_info, "label", ""))
        if getattr(album_info, "mediums", None):
            disc_total = _int_or_zero(album_info.mediums)
        elif getattr(album_info, "tracks", None):
            max_med = max(
                (_int_or_zero(getattr(t, "medium", 0)) or 1) for t in album_info.tracks
            )
            if max_med > 0:
                disc_total = max_med

    info_medium_total = _int_or_zero(getattr(info, "medium_total", 0))
    if info_medium_total > 0:
        track_total = info_medium_total
    elif album_info is not None and getattr(album_info, "tracks", None):
        all_tracks = list(album_info.tracks)
        same_medium = [
            t
            for t in all_tracks
            if (_int_or_zero(getattr(t, "medium", 0)) or 1) == disc_num
        ]
        track_total = len(same_medium) if same_medium else len(all_tracks)

    title = _str_or_empty(getattr(info, "title", "")) or before.get("title", "")
    artists = (
        _extract_info_artists(info)
        or album_artists
        or _normalize_artists(before.get("artists"), before.get("artist", ""))
    )
    artist = _join_artists(artists)
    track_num = (
        _int_or_zero(getattr(info, "medium_index", 0))
        or _int_or_zero(getattr(info, "index", 0))
        or before.get("track", 0)
    )
    mb_recording_id = _str_or_empty(getattr(info, "track_id", "")) or before.get(
        "mbRecordingId", ""
    )
    isrc = _str_or_empty(getattr(info, "isrc", ""))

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
    if not mb_release_group_id:
        mb_release_group_id = _str_or_empty(getattr(info, "releasegroup_id", ""))
    if not barcode:
        barcode = _str_or_empty(getattr(info, "barcode", ""))
    if not catalognum:
        catalognum = _str_or_empty(getattr(info, "catalognum", ""))
    if not label:
        label = _str_or_empty(getattr(info, "label", ""))

    tags = {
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
    _attach_tier1_tags(
        tags,
        before,
        mb_release_group_id=mb_release_group_id,
        isrc=isrc,
        barcode=barcode,
        catalognum=catalognum,
        label=label,
    )
    return tags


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


def _compute_track_distance(
    before: dict[str, Any],
    after: dict[str, Any],
    track_info: Any,
    raw_match_distance: Any,
    album_dist: float,
    item: Any = None,
) -> float:
    """Extract per-track distance from beets Distance.tracks or compute a per-track comparison."""
    tracks_map = getattr(raw_match_distance, "tracks", None)
    if isinstance(tracks_map, dict):
        for key in (track_info, item):
            if key is None:
                continue
            try:
                if key in tracks_map:
                    return round(_distance_to_float(tracks_map[key]), 4)
            except TypeError:
                pass

    # Fallback: per-track comparison using title, artist, and duration.
    b_title = _str_or_empty(before.get("title", ""))
    b_artist = _str_or_empty(before.get("artist", ""))
    b_dur = float(before.get("duration") or 0.0)
    a_title = _str_or_empty(after.get("title", ""))
    a_artists = after.get("artists") or _split_artist_string(after.get("artist", ""))
    a_dur = float(getattr(track_info, "length", 0) or 0.0)

    weights = 0.0
    sim_sum = 0.0
    if b_title and a_title:
        sim_sum += 0.45 * _title_similarity(b_title, a_title)
        weights += 0.45
    if b_artist and a_artists:
        sim_sum += 0.30 * _artist_similarity(b_artist, a_artists)
        weights += 0.30
    if b_dur > 0 and a_dur > 0:
        sim_sum += 0.25 * _duration_score(b_dur, a_dur)
        weights += 0.25

    if weights <= 0:
        return round(album_dist, 4)

    sim = (sim_sum / weights) * _gross_length_mismatch_multiplier(b_dur, a_dur)
    track_dist = max(0.0, min(1.0, 1.0 - sim))
    return round(track_dist, 4)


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

    # Perform real AcoustID fingerprinting & lookup before invoking beets autotagger,
    # populating beetsplug.chroma caches so chroma actually contributes candidates & bonuses.
    acoustid_results: dict[str, dict[str, Any] | None] = {}
    if use_acoustid and shutil.which("fpcalc"):
        resolved_key = _resolve_acoustid_key(acoustid_key)
        for p, item in zip(files, items):
            res = _acoustid_lookup_file(p, resolved_key)
            acoustid_results[p] = res
            _populate_chroma_cache(item, res)

    release_cache: dict[str, dict[str, Any] | None] = {}
    candidates_out: list[dict[str, Any]] = []

    if len(items) == 1:
        before = current_tags[0]
        acoustid_cands = _resolve_acoustid_singleton_candidates(
            before=before,
            lookup_result=acoustid_results.get(files[0]),
            singleton_template=singleton_template,
            release_cache=release_cache,
        )
        candidates_out.extend(acoustid_cands)

        # Never suppress metadata fallback when all strong AcoustID candidates are compilations/VA,
        # OR when before["album"] is non-empty (and non-generic) and no strong AcoustID candidate
        # matches before["album"].
        input_is_comp = _input_is_compilation(before)
        before_album = _str_or_empty(before.get("album"))
        has_real_album = bool(before_album) and not _is_generic_album_name(before_album)

        def _is_acceptable_strong_acoustid(cand: dict[str, Any]) -> bool:
            if float(cand.get("confidence", 0.0) or 0.0) < 85.0 or not cand.get("album"):
                return False
            tracks = cand.get("tracks") or []
            after = tracks[0].get("after") if (tracks and isinstance(tracks[0], dict)) else {}
            if not input_is_comp:
                if _is_various_artists(_str_or_empty(cand.get("artist"))):
                    return False
                if isinstance(after, dict) and _is_various_artists(_str_or_empty(after.get("albumArtist"))):
                    return False
                rel_id = _str_or_empty(cand.get("id"))
                cached_rel = release_cache.get(rel_id)
                if isinstance(cached_rel, dict) and _release_is_compilation(cached_rel):
                    return False
            if has_real_album:
                if _similarity2(before_album, _str_or_empty(cand.get("album"))) < 0.65:
                    return False
            return True

        has_strong_acoustid = any(_is_acceptable_strong_acoustid(c) for c in acoustid_cands)
        if not has_strong_acoustid:
            meta_cands = _identify_singleton_from_metadata(
                before=before,
                item=items[0],
                tag_item_fn=tag_item,
                singleton_template=singleton_template,
                release_cache=release_cache,
            )
            candidates_out.extend(meta_cands)
    else:
        total_items = len(items)

        # Compute cluster-level input consensus for Picard-grade album discipline.
        input_is_comp = any(_input_is_compilation(t) for t in current_tags)
        album_counts: dict[str, tuple[int, str]] = {}
        artist_counts: dict[str, tuple[int, str]] = {}
        input_barcode = ""
        input_catalognum = ""
        input_mb_release_id = ""
        for t in current_tags:
            alb = _str_or_empty(t.get("album"))
            if alb and not _is_generic_album_name(alb):
                k = _normalize_text(alb)
                cnt, orig = album_counts.get(k, (0, alb))
                album_counts[k] = (cnt + 1, orig)
            aa = _str_or_empty(t.get("albumArtist") or t.get("artist"))
            if aa and not _is_various_artists(aa):
                k = _normalize_text(aa)
                cnt, orig = artist_counts.get(k, (0, aa))
                artist_counts[k] = (cnt + 1, orig)
            if not input_barcode and t.get("barcode"):
                input_barcode = _normalize_barcode(t.get("barcode"))
            if not input_catalognum and t.get("catalognum"):
                input_catalognum = _normalize_identifier(t.get("catalognum"))
            if not input_mb_release_id and t.get("mbReleaseId"):
                input_mb_release_id = _str_or_empty(t.get("mbReleaseId")).lower()

        input_album = max(album_counts.values(), key=lambda x: x[0])[1] if album_counts else ""
        input_album_artist = (
            max(artist_counts.values(), key=lambda x: x[0])[1] if artist_counts else ""
        )

        seen_rel_ids: set[str] = set()

        def _append_mb_release_candidate(
            rel_data: dict[str, Any] | None,
            data_source: str,
            *,
            acoustid_vote_ratio: float = 0.0,
        ) -> None:
            if not isinstance(rel_data, dict):
                return
            rel_id = _str_or_empty(rel_data.get("id")).lower()
            if not rel_id or rel_id in seen_rel_ids:
                return
            seen_rel_ids.add(rel_id)

            cand = _build_release_candidate_for_files(
                before_list=current_tags,
                release_data=rel_data,
                path_template=path_template,
                singleton_template=singleton_template,
                data_source=data_source,
            )
            dist = float(cand.get("distance", 1.0) or 1.0)

            cand_album = _str_or_empty(rel_data.get("title"))
            cand_artists = _extract_mb_artists(
                rel_data.get("artist-credit") or rel_data.get("artists") or []
            )
            cand_is_va = _release_has_various_artists(rel_data)
            cand_is_comp = _release_is_compilation(rel_data)
            cand_status = _str_or_empty(rel_data.get("status")).casefold()
            ids = _extract_release_identifiers(rel_data)

            has_exact_id = bool(
                (input_mb_release_id and rel_id == input_mb_release_id)
                or (input_barcode and ids["barcode"] and input_barcode == ids["barcode"])
                or (input_catalognum and input_catalognum in ids["catalognums"])
            )

            if has_exact_id:
                dist = max(0.0, dist * 0.65)
            else:
                if acoustid_vote_ratio >= 0.5:
                    dist = max(0.0, dist - min(0.10, acoustid_vote_ratio * 0.10))
                if not input_is_comp:
                    if cand_is_va:
                        dist = min(1.0, dist + 0.22)
                    elif cand_is_comp:
                        dist = min(1.0, dist + 0.14)
                if cand_status in ("bootleg", "pseudo-release"):
                    dist = min(1.0, dist + 0.18)
                if (
                    input_album_artist
                    and cand_artists
                    and not cand_is_va
                    and _artist_similarity(input_album_artist, cand_artists) < 0.40
                ):
                    dist = min(1.0, dist + 0.18)
                if (
                    input_album
                    and cand_album
                    and _similarity2(input_album, cand_album) < 0.35
                ):
                    dist = min(1.0, dist + 0.12)

            cand_track_count = _int_or_zero(cand.get("trackCount"))
            if (
                total_items > 0
                and cand_track_count > total_items + 5
                and not input_is_comp
                and not has_exact_id
            ):
                extra_ratio = float(cand_track_count - total_items) / float(total_items)
                dist = min(1.0, dist + min(0.15, extra_ratio * 0.05))

            cand["distance"] = round(max(0.0, min(1.0, dist)), 4)
            cand["confidence"] = _confidence_from_distance(cand["distance"])
            candidates_out.append(cand)

        # 1. Direct Tier-1 lookup via shared MB Release ID, Barcode, or Catalog Number.
        if input_mb_release_id:
            rel_data = _fetch_mb_release(input_mb_release_id, release_cache)
            if rel_data:
                _append_mb_release_candidate(rel_data, "MusicBrainz (ID)")
        elif input_barcode or input_catalognum:
            tier1_queries: list[str] = []
            if input_barcode:
                tier1_queries.append(f"barcode:{input_barcode}")
            if input_catalognum:
                tier1_queries.append(f'catno:"{_escape_lucene_phrase(input_catalognum)}"')
            for tq in tier1_queries:
                search_res = _mb_get_json("release", params={"query": tq, "limit": 3})
                if not search_res:
                    continue
                for rel_hit in (search_res.get("releases") or [])[:2]:
                    rid = _str_or_empty(rel_hit.get("id"))
                    if rid:
                        full_rel = _fetch_mb_release(rid, release_cache)
                        if full_rel:
                            _append_mb_release_candidate(full_rel, "MusicBrainz (ID)")

        # 2. AcoustID release-vote consensus across fingerprinted tracks.
        if acoustid_results:
            vote_counts: dict[str, int] = {}
            vote_score_sums: dict[str, float] = {}
            vote_rel_meta: dict[str, dict[str, Any]] = {}
            for p, res_aid in acoustid_results.items():
                if not res_aid:
                    continue
                file_rel_best_score: dict[str, float] = {}
                for r_entry in res_aid.get("results") or []:
                    sc = float(r_entry.get("score", 0.0) or 0.0)
                    if sc < ACOUSTID_MIN_SCORE:
                        continue
                    for rec in r_entry.get("recordings") or []:
                        if not isinstance(rec, dict):
                            continue
                        for rel in _extract_acoustid_releases(rec):
                            rid = _str_or_empty(rel.get("id")).lower()
                            if not rid:
                                continue
                            if sc > file_rel_best_score.get(rid, -1.0):
                                file_rel_best_score[rid] = sc
                            if rid not in vote_rel_meta:
                                vote_rel_meta[rid] = rel
                for rid, best_sc in file_rel_best_score.items():
                    vote_counts[rid] = vote_counts.get(rid, 0) + 1
                    vote_score_sums[rid] = vote_score_sums.get(rid, 0.0) + best_sc

            if vote_counts:
                ranked_votes = sorted(
                    vote_counts.keys(),
                    key=lambda rid: (
                        vote_counts[rid],
                        vote_score_sums[rid] / float(vote_counts[rid]),
                        _rank_mb_release(
                            vote_rel_meta[rid],
                            prefer_compilation=input_is_comp,
                            hint_album=input_album,
                            hint_artist=input_album_artist,
                        ),
                    ),
                    reverse=True,
                )
                for rid in ranked_votes[:2]:
                    if rid in seen_rel_ids:
                        continue
                    full_rel = _fetch_mb_release(rid, release_cache)
                    if full_rel:
                        ratio = float(vote_counts[rid]) / float(max(1, total_items))
                        _append_mb_release_candidate(
                            full_rel,
                            "AcoustID / MusicBrainz",
                            acoustid_vote_ratio=ratio,
                        )

        # 3. Standard beets tag_album autotagger matching.
        res = _call_tag_album(tag_album, items)
        raw_candidates = _extract_candidates(res)

        for idx, match in enumerate(raw_candidates):
            raw_dist = getattr(match, "distance", 1.0)
            dist = _distance_to_float(raw_dist)
            info = getattr(match, "info", None)
            mapping = getattr(match, "mapping", {}) or {}
            album_id = _str_or_empty(getattr(info, "album_id", "")) if info else ""
            if album_id:
                seen_rel_ids.add(album_id.lower())
            cand_id = album_id or f"album-{idx + 1}"

            # Penalize incomplete track mappings so partial matches don't claim high confidence.
            if total_items > 0 and len(mapping) < total_items:
                missing_ratio = float(total_items - len(mapping)) / float(total_items)
                dist = min(1.0, dist + missing_ratio * 0.45)

            # Picard-grade album scoring: Tier-1 identifiers, VA/compilation/bootleg discipline,
            # artist/album contradiction discriminators, and track-count sanity.
            if info is not None:
                cand_album = _str_or_empty(getattr(info, "album", ""))
                cand_artists = _extract_info_artists(info)
                cand_artist_id = _str_or_empty(getattr(info, "artist_id", ""))
                cand_is_va = _is_various_artists("", mbid=cand_artist_id) or any(
                    _is_various_artists(a) for a in cand_artists
                )
                cand_types_raw = [
                    _str_or_empty(getattr(info, "albumtype", "")).casefold()
                ] + [
                    _str_or_empty(t).casefold()
                    for t in (getattr(info, "albumtypes", None) or [])
                ]
                cand_types = {t for t in cand_types_raw if t}
                cand_is_comp = bool(cand_types & _COMPILATION_SECONDARY_TYPES)
                cand_status = _str_or_empty(getattr(info, "albumstatus", "")).casefold()

                # Tier 1: Exact MB release ID / barcode / catalognum match boost.
                has_exact_id = False
                if input_mb_release_id and album_id.lower() == input_mb_release_id:
                    has_exact_id = True
                cand_barcode = _normalize_barcode(getattr(info, "barcode", ""))
                if input_barcode and cand_barcode and input_barcode == cand_barcode:
                    has_exact_id = True
                cand_cat = _normalize_identifier(getattr(info, "catalognum", ""))
                if input_catalognum and cand_cat and input_catalognum == cand_cat:
                    has_exact_id = True

                if has_exact_id:
                    dist = max(0.0, dist * 0.65)
                else:
                    if not input_is_comp:
                        if cand_is_va:
                            dist = min(1.0, dist + 0.22)
                        elif cand_is_comp:
                            dist = min(1.0, dist + 0.14)
                    if cand_status in ("bootleg", "pseudo-release"):
                        dist = min(1.0, dist + 0.18)

                    # Artist & album contradiction discriminators.
                    if (
                        input_album_artist
                        and cand_artists
                        and not cand_is_va
                        and _artist_similarity(input_album_artist, cand_artists) < 0.40
                    ):
                        dist = min(1.0, dist + 0.18)
                    if (
                        input_album
                        and cand_album
                        and _similarity2(input_album, cand_album) < 0.35
                    ):
                        dist = min(1.0, dist + 0.12)

                # Track-count sanity (avoid 40-track compilation matching a 10-track studio album).
                cand_track_count = len(getattr(info, "tracks", []) or [])
                if (
                    total_items > 0
                    and cand_track_count > total_items + 5
                    and not input_is_comp
                    and not has_exact_id
                ):
                    extra_ratio = float(cand_track_count - total_items) / float(total_items)
                    dist = min(1.0, dist + min(0.15, extra_ratio * 0.05))

            track_matches: list[dict[str, Any]] = []
            for item, track_info in mapping.items():
                item_path = getattr(item, "path", b"")
                if isinstance(item_path, bytes):
                    item_path = item_path.decode("utf-8", errors="surrogateescape")
                before = tags_by_path.get(item_path) or read_mediafile_tags(item_path)
                after = _track_info_to_tags(track_info, before, album_info=info)
                ext = os.path.splitext(item_path)[1]
                dest_rel = render_path(path_template, after, ext)
                track_dist = _compute_track_distance(
                    before=before,
                    after=after,
                    track_info=track_info,
                    raw_match_distance=raw_dist,
                    album_dist=dist,
                    item=item,
                )
                track_matches.append(
                    {
                        "sourcePath": item_path,
                        "before": before,
                        "after": after,
                        "destPath": dest_rel,
                        "distance": track_dist,
                    }
                )

            track_matches.sort(
                key=lambda t: (t["after"].get("disc", 1), t["after"].get("track", 0))
            )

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

        # 4. MB WS/2 release search fallback when no strong album candidate was found.
        has_strong_album = any(
            float(c.get("confidence", 0.0) or 0.0) >= 70.0 for c in candidates_out
        )
        if not has_strong_album:
            fallback_album = input_album
            fallback_artist = input_album_artist
            if not fallback_album and files:
                parent_name = os.path.basename(os.path.dirname(os.path.abspath(files[0])))
                if parent_name and not _is_generic_album_name(parent_name):
                    fallback_album = parent_name
            lucene_q = _build_lucene_query(
                artist=fallback_artist,
                album=fallback_album,
                mode="release",
            )
            if lucene_q:
                rel_search = _mb_get_json("release", params={"query": lucene_q, "limit": 5})
                if rel_search:
                    rel_hits = [
                        r
                        for r in (rel_search.get("releases") or [])
                        if isinstance(r, dict) and _str_or_empty(r.get("id"))
                    ]
                    rel_hits.sort(
                        key=lambda r: _score_release_search_hit(
                            r, fallback_album, fallback_artist, total_items
                        ),
                        reverse=True,
                    )
                    fetched = 0
                    for rel_hit in rel_hits:
                        rid = _str_or_empty(rel_hit.get("id")).lower()
                        if not rid or rid in seen_rel_ids:
                            continue
                        full_rel = _fetch_mb_release(rid, release_cache)
                        if full_rel:
                            _append_mb_release_candidate(full_rel, "MusicBrainz")
                            fetched += 1
                            if fetched >= 3:
                                break

    return {
        "currentTags": current_tags,
        "candidates": filter_candidates(candidates_out, max_results=12),
    }


def extract_mbid(raw: str) -> tuple[str, str]:
    """Extract (kind, uuid) from a bare UUID or MusicBrainz release/recording URL.

    Returns ("release", uuid), ("recording", uuid), ("", uuid), or ("", "") if invalid.
    """
    text = _str_or_empty(raw)
    if not text:
        return ("", "")
    if _UUID_RE.match(text):
        return ("", text.lower())
    m = _MB_URL_RE.search(text)
    if m:
        return (m.group(1).lower(), m.group(2).lower())
    return ("", "")


def _extract_filename_track_disc(filename: str) -> tuple[int, int]:
    base = os.path.basename(filename or "")
    stem = os.path.splitext(base)[0].strip()
    if not stem:
        return (0, 0)
    if re.match(r"^\s*(?:19|20)\d{2}\b", stem):
        return (0, 0)
    m_dt = _FILENAME_DISC_TRACK_RE.match(stem)
    if m_dt:
        return (_int_or_zero(m_dt.group(1)), _int_or_zero(m_dt.group(2)))
    m_t = _FILENAME_TRACK_ONLY_RE.match(stem)
    if m_t:
        return (0, _int_or_zero(m_t.group(1) or m_t.group(2)))
    return (0, 0)


def _blank_track_tags(path: str) -> dict[str, Any]:
    filename = os.path.basename(path or "")
    ext = os.path.splitext(filename)[1].lstrip(".").lower()
    return {
        "path": path or "",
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
        "mbRecordingId": "",
        "mbReleaseId": "",
    }


def _normalize_search_before_tags(
    files: list[str],
    raw_current_tags: Any,
) -> list[dict[str, Any]]:
    tags_by_path: dict[str, dict[str, Any]] = {}
    ordered_provided: list[dict[str, Any]] = []
    if isinstance(raw_current_tags, list):
        for entry in raw_current_tags:
            if not isinstance(entry, dict):
                continue
            p = _str_or_empty(entry.get("path"))
            item = dict(entry)
            if p and not _str_or_empty(item.get("filename")):
                item["filename"] = os.path.basename(p)
            ordered_provided.append(item)
            if p:
                tags_by_path[p] = item

    if not files:
        return ordered_provided

    out: list[dict[str, Any]] = []
    for idx, p in enumerate(files):
        if p in tags_by_path:
            out.append(tags_by_path[p])
            continue
        if idx < len(ordered_provided) and not _str_or_empty(ordered_provided[idx].get("path")):
            item = dict(ordered_provided[idx])
            item["path"] = p
            item["filename"] = os.path.basename(p)
            out.append(item)
            continue
        if os.path.isfile(p):
            try:
                out.append(read_mediafile_tags(p))
                continue
            except Exception:
                pass
        out.append(_blank_track_tags(p))
    return out


def _flatten_release_tracks(release_data: dict[str, Any]) -> tuple[list[dict[str, Any]], int, str]:
    """Flatten MusicBrainz release media/tracks into an ordered list of track dicts."""
    media_list = release_data.get("media") or release_data.get("mediums") or []
    disc_total = len(media_list) or _int_or_zero(release_data.get("medium_count")) or 1
    flat: list[dict[str, Any]] = []
    total_tracks = 0
    media_formats: list[str] = []

    for m_idx, medium in enumerate(media_list):
        if not isinstance(medium, dict):
            continue
        disc_num = _int_or_zero(medium.get("position")) or (m_idx + 1)
        m_fmt = _str_or_empty(medium.get("format"))
        if m_fmt and m_fmt not in media_formats:
            media_formats.append(m_fmt)
        raw_tracks = medium.get("tracks") or medium.get("track") or []
        m_track_total = (
            _int_or_zero(medium.get("track-count") or medium.get("track_count")) or len(raw_tracks)
        )
        total_tracks += m_track_total

        for t_idx, trk in enumerate(raw_tracks):
            if not isinstance(trk, dict):
                continue
            pos = _int_or_zero(trk.get("position") or trk.get("number")) or (t_idx + 1)
            rec_obj = trk.get("recording") if isinstance(trk.get("recording"), dict) else {}
            t_rec_id = _str_or_empty(rec_obj.get("id"))
            t_title = _str_or_empty(trk.get("title")) or _str_or_empty(rec_obj.get("title"))
            t_artists = _extract_mb_artists(
                trk.get("artist-credit")
                or trk.get("artists")
                or rec_obj.get("artist-credit")
                or []
            )
            raw_len = trk.get("length") or rec_obj.get("length") or 0
            t_dur = 0.0
            if raw_len:
                val = float(raw_len)
                t_dur = val / 1000.0 if val > 10000 else val
            raw_isrcs = rec_obj.get("isrcs") or trk.get("isrcs") or []
            t_isrcs: list[str] = []
            t_isrcs_raw: list[str] = []
            for raw_isrc in raw_isrcs:
                raw_s = _str_or_empty(raw_isrc)
                ni = _normalize_identifier(raw_s)
                if ni and ni not in t_isrcs:
                    t_isrcs.append(ni)
                    t_isrcs_raw.append(raw_s)
            flat.append(
                {
                    "disc": disc_num,
                    "disc_total": disc_total,
                    "track": pos,
                    "track_total": m_track_total or len(raw_tracks),
                    "media_fmt": m_fmt,
                    "title": t_title,
                    "artists": t_artists,
                    "recording_id": t_rec_id,
                    "duration": t_dur,
                    "isrcs": t_isrcs,
                    "isrc": t_isrcs_raw[0] if t_isrcs_raw else "",
                }
            )

    if total_tracks <= 0:
        total_tracks = (
            _int_or_zero(release_data.get("track-count") or release_data.get("track_count"))
            or len(flat)
        )
    media_str = " + ".join(media_formats) if media_formats else ""
    return flat, total_tracks, media_str


def _score_file_to_release_track(
    before: dict[str, Any],
    rtrack: dict[str, Any],
    prefer_recording_id: str = "",
) -> float:
    """Compute a similarity score in [0.0, 1.0] between a local file and a release track."""
    rec_id = _str_or_empty(rtrack.get("recording_id"))
    if rec_id and (
        (prefer_recording_id and rec_id == prefer_recording_id)
        or (_str_or_empty(before.get("mbRecordingId")) == rec_id)
    ):
        return 0.99

    b_isrc = _normalize_identifier(before.get("isrc"))
    r_isrcs = rtrack.get("isrcs") or []
    if b_isrc and r_isrcs and b_isrc in r_isrcs:
        return 0.99

    q_title = _str_or_empty(before.get("title"))
    q_artist = _str_or_empty(before.get("artist"))
    if not q_title or not q_artist:
        fn = before.get("filename") or before.get("path") or ""
        hints = parse_filename_hints(fn)
        if hints:
            if not q_title:
                q_title = _str_or_empty(hints[0].get("title"))
            if not q_artist:
                q_artist = _str_or_empty(hints[0].get("artist"))
        if not q_title:
            q_title = _clean_filename_stem(fn)

    r_title = _str_or_empty(rtrack.get("title"))
    r_artists = rtrack.get("artists") or []
    b_track = _int_or_zero(before.get("track"))
    b_disc = _int_or_zero(before.get("disc"))
    if b_track <= 0:
        fn_disc, fn_track = _extract_filename_track_disc(
            before.get("filename") or before.get("path") or ""
        )
        if fn_track > 0:
            b_track = fn_track
        if b_disc <= 0 and fn_disc > 0:
            b_disc = fn_disc

    b_dur = float(before.get("duration") or 0.0)
    r_dur = float(rtrack.get("duration") or 0.0)

    sim_sum = 0.0
    weights = 0.0
    if q_title and r_title:
        sim_sum += 0.42 * _title_similarity(q_title, r_title)
        weights += 0.42
    if q_artist and r_artists:
        sim_sum += 0.18 * _artist_similarity(q_artist, r_artists)
        weights += 0.18
    if b_track > 0 and _int_or_zero(rtrack.get("track")) > 0:
        if b_track == rtrack["track"] and (b_disc <= 0 or b_disc == rtrack["disc"]):
            num_sim = 1.0
        elif b_track == rtrack["track"]:
            num_sim = 0.5
        else:
            num_sim = 0.0
        sim_sum += 0.20 * num_sim
        weights += 0.20
    if b_dur > 0 and r_dur > 0:
        sim_sum += 0.20 * _duration_score(b_dur, r_dur)
        weights += 0.20

    if weights <= 0.0:
        return 0.50
    score = (sim_sum / weights) * _gross_length_mismatch_multiplier(b_dur, r_dur)
    return max(0.0, min(1.0, score))


def _linear_sum_assignment(cost_matrix: list[list[float]]) -> list[tuple[int, int]]:
    """Optimal bipartite linear sum assignment (Hungarian algorithm, pure Python, O(n^2*m))."""
    if not cost_matrix or not cost_matrix[0]:
        return []
    n_rows = len(cost_matrix)
    n_cols = len(cost_matrix[0])
    transposed = False
    if n_rows > n_cols:
        cost = [[cost_matrix[r][c] for r in range(n_rows)] for c in range(n_cols)]
        n_rows, n_cols = n_cols, n_rows
        transposed = True
    else:
        cost = cost_matrix

    u = [0.0] * (n_rows + 1)
    v = [0.0] * (n_cols + 1)
    p = [0] * (n_cols + 1)
    way = [0] * (n_cols + 1)
    inf = float("inf")

    for i in range(1, n_rows + 1):
        p[0] = i
        j0 = 0
        minv = [inf] * (n_cols + 1)
        used = [False] * (n_cols + 1)
        while True:
            used[j0] = True
            i0 = p[j0]
            delta = inf
            j1 = 0
            row = cost[i0 - 1]
            for j in range(1, n_cols + 1):
                if not used[j]:
                    cur = row[j - 1] - u[i0] - v[j]
                    if cur < minv[j]:
                        minv[j] = cur
                        way[j] = j0
                    if minv[j] < delta:
                        delta = minv[j]
                        j1 = j
            for j in range(n_cols + 1):
                if used[j]:
                    u[p[j]] += delta
                    v[j] -= delta
                else:
                    minv[j] -= delta
            j0 = j1
            if p[j0] == 0:
                break
        while True:
            j1 = way[j0]
            p[j0] = p[j1]
            j0 = j1
            if j0 == 0:
                break

    result: list[tuple[int, int]] = []
    for j in range(1, n_cols + 1):
        if p[j] > 0:
            r_idx = p[j] - 1
            c_idx = j - 1
            result.append((c_idx, r_idx) if transposed else (r_idx, c_idx))
    result.sort()
    return result


def _build_release_candidate_for_files(
    before_list: list[dict[str, Any]],
    release_data: dict[str, Any],
    path_template: str,
    singleton_template: str,
    data_source: str = "MusicBrainz (ID)",
    prefer_recording_id: str = "",
) -> dict[str, Any]:
    """Map 1 or N local files onto a full MusicBrainz release dict with optimal bipartite assignment."""
    rel_id = _str_or_empty(release_data.get("id"))
    album_title = _str_or_empty(release_data.get("title"))
    album_artists = _extract_mb_artists(
        release_data.get("artist-credit") or release_data.get("artists") or []
    )
    year = _parse_year_from_date(release_data.get("date"))
    country = _str_or_empty(release_data.get("country"))
    label = _extract_release_label(release_data)
    rg_id = _extract_release_group_id(release_data)
    barcode = _str_or_empty(release_data.get("barcode"))
    catalognum = _extract_release_catalognum(release_data)
    flat_tracks, total_track_count, media_fmt = _flatten_release_tracks(release_data)

    is_singleton = len(before_list) == 1
    tmpl = singleton_template if is_singleton else path_template

    # Determine file -> release track assignments.
    assignments: dict[int, tuple[int, float]] = {}
    if len(before_list) == 1 and flat_tracks:
        best_idx = 0
        best_score = -1.0
        for r_idx, rtrk in enumerate(flat_tracks):
            sc = _score_file_to_release_track(
                before_list[0], rtrk, prefer_recording_id=prefer_recording_id
            )
            if sc > best_score:
                best_score = sc
                best_idx = r_idx
        assignments[0] = (best_idx, max(0.0, best_score))
    elif len(before_list) > 1 and flat_tracks:
        score_matrix: list[list[float]] = []
        cost_matrix: list[list[float]] = []
        for f_idx, before in enumerate(before_list):
            s_row: list[float] = []
            c_row: list[float] = []
            for r_idx, rtrk in enumerate(flat_tracks):
                sc = _score_file_to_release_track(
                    before, rtrk, prefer_recording_id=prefer_recording_id
                )
                s_row.append(sc)
                # Minimize (1 - score) with tiny positional tie-breaker.
                c_row.append((1.0 - sc) + 1e-6 * abs(f_idx - r_idx) + 1e-9 * r_idx)
            score_matrix.append(s_row)
            cost_matrix.append(c_row)
        for f_idx, r_idx in _linear_sum_assignment(cost_matrix):
            assignments[f_idx] = (r_idx, score_matrix[f_idx][r_idx])

    track_matches: list[dict[str, Any]] = []
    for f_idx, before in enumerate(before_list):
        if f_idx in assignments:
            r_idx, pair_score = assignments[f_idx]
            rtrk = flat_tracks[r_idx]
            t_artists = (
                rtrk["artists"]
                or album_artists
                or _normalize_artists(before.get("artists"), before.get("artist", ""))
            )
            eff_album_artists = album_artists or list(t_artists)
            after = {
                "path": before.get("path", ""),
                "filename": before.get("filename", ""),
                "title": rtrk["title"] or before.get("title", ""),
                "artist": _join_artists(t_artists),
                "artists": t_artists,
                "album": album_title or before.get("album", ""),
                "albumArtist": _join_artists(eff_album_artists),
                "albumArtists": eff_album_artists,
                "genre": before.get("genre", ""),
                "year": year or before.get("year", 0),
                "track": rtrk["track"] or before.get("track", 0),
                "trackTotal": rtrk["track_total"] or total_track_count or before.get("trackTotal", 0),
                "disc": rtrk["disc"] or before.get("disc", 0) or 1,
                "discTotal": rtrk["disc_total"] or before.get("discTotal", 0) or 1,
                "duration": before.get("duration", 0) or _int_or_zero(round(rtrk["duration"])),
                "format": before.get("format", ""),
                "mbRecordingId": rtrk["recording_id"] or before.get("mbRecordingId", ""),
                "mbReleaseId": rel_id or before.get("mbReleaseId", ""),
            }
            _attach_tier1_tags(
                after,
                before,
                mb_release_group_id=rg_id,
                isrc=_str_or_empty(rtrk.get("isrc")),
                barcode=barcode,
                catalognum=catalognum,
                label=label,
            )
            track_dist = round(max(0.0, min(1.0, 1.0 - pair_score)), 4)
        else:
            t_artists = (
                _normalize_artists(before.get("artists"), before.get("artist", ""))
                or album_artists
            )
            eff_album_artists = album_artists or list(t_artists)
            after = {
                "path": before.get("path", ""),
                "filename": before.get("filename", ""),
                "title": before.get("title", ""),
                "artist": _join_artists(t_artists),
                "artists": t_artists,
                "album": album_title or before.get("album", ""),
                "albumArtist": _join_artists(eff_album_artists),
                "albumArtists": eff_album_artists,
                "genre": before.get("genre", ""),
                "year": year or before.get("year", 0),
                "track": before.get("track", 0) or (f_idx + 1),
                "trackTotal": total_track_count or before.get("trackTotal", 0) or len(before_list),
                "disc": before.get("disc", 0) or 1,
                "discTotal": before.get("discTotal", 0) or 1,
                "duration": before.get("duration", 0),
                "format": before.get("format", ""),
                "mbRecordingId": before.get("mbRecordingId", ""),
                "mbReleaseId": rel_id or before.get("mbReleaseId", ""),
            }
            _attach_tier1_tags(
                after,
                before,
                mb_release_group_id=rg_id,
                barcode=barcode,
                catalognum=catalognum,
                label=label,
            )
            track_dist = 0.65 if flat_tracks else 0.35

        ext = os.path.splitext(before.get("path", ""))[1]
        dest_rel = render_path(tmpl, after, ext)
        track_matches.append(
            {
                "sourcePath": before.get("path", ""),
                "before": before,
                "after": after,
                "destPath": dest_rel,
                "distance": track_dist,
            }
        )

    if len(track_matches) > 1:
        track_matches.sort(
            key=lambda t: (
                t["after"].get("disc", 1),
                t["after"].get("track", 0),
                t.get("sourcePath", ""),
            )
        )

    if track_matches:
        avg_sim = sum(1.0 - float(t["distance"]) for t in track_matches) / float(len(track_matches))
        # Penalize unmatched release tracks for multi-track batches.
        if len(before_list) > 1 and total_track_count > len(assignments) and total_track_count > 0:
            unmatched_ratio = float(total_track_count - len(assignments)) / float(total_track_count)
            avg_sim = max(0.0, avg_sim - min(0.20, unmatched_ratio * 0.25))
        conf = round(max(0.0, min(99.5, avg_sim * 100.0)), 2)
        dist = round(max(0.0, min(1.0, 1.0 - (conf / 100.0))), 4)
    else:
        conf = 95.0
        dist = 0.05

    cand_artist = _join_artists(album_artists)
    if not cand_artist and track_matches:
        cand_artist = track_matches[0]["after"].get("artist", "")

    return {
        "id": rel_id or "release-1",
        "dataSource": data_source,
        "album": album_title,
        "artist": cand_artist,
        "year": year,
        "country": country,
        "media": media_fmt,
        "label": label,
        "trackCount": total_track_count or len(track_matches),
        "confidence": conf,
        "distance": dist,
        "coverUrl": _cover_url_for_release(rel_id),
        "tracks": track_matches,
    }


def _build_lucene_query(
    *,
    artist: str = "",
    album: str = "",
    title: str = "",
    query: str = "",
    mode: str = "recording",
) -> str:
    parts: list[str] = []
    clean_artist = _escape_lucene_phrase(unicodedata.normalize("NFKC", artist or ""))
    clean_album = _escape_lucene_phrase(album or "")
    clean_title = _escape_lucene_phrase(title or "")
    clean_query = _str_or_empty(query)

    if mode == "release":
        if clean_album:
            parts.append(f'release:"{clean_album}"')
        if clean_artist:
            parts.append(f'artist:"{clean_artist}"')
        if clean_title:
            parts.append(f'"{clean_title}"')
    else:
        if clean_title:
            parts.append(f'recording:"{clean_title}"')
        if clean_artist:
            parts.append(f'artist:"{clean_artist}"')
        if clean_album:
            parts.append(f'release:"{clean_album}"')

    if clean_query:
        if parts:
            parts.append(f"({clean_query})")
        else:
            parts.append(clean_query)

    return " AND ".join(parts)


def _lookup_release_by_id(
    release_id: str,
    before_list: list[dict[str, Any]],
    path_template: str,
    singleton_template: str,
) -> list[dict[str, Any]]:
    data = _mb_get_json(
        f"release/{release_id}",
        params={"inc": "recordings artist-credits release-groups labels media isrcs"},
    )
    if not data or not _str_or_empty(data.get("id")):
        return []
    return [
        _build_release_candidate_for_files(
            before_list=before_list,
            release_data=data,
            path_template=path_template,
            singleton_template=singleton_template,
            data_source="MusicBrainz (ID)",
        )
    ]


def _lookup_recording_by_id(
    recording_id: str,
    before_list: list[dict[str, Any]],
    limit: int,
    path_template: str,
    singleton_template: str,
) -> list[dict[str, Any]]:
    rec = _mb_get_json(
        f"recording/{recording_id}",
        params={"inc": "releases artist-credits release-groups media isrcs"},
    )
    if not rec or not _str_or_empty(rec.get("id")):
        return []

    rec_id = _str_or_empty(rec.get("id"))
    rec_title = _str_or_empty(rec.get("title"))
    rec_artists = _extract_mb_artists(rec.get("artist-credit") or [])
    rec_dur = float(rec.get("length") or 0.0) / 1000.0 if rec.get("length") else 0.0

    primary_before = before_list[0] if before_list else _blank_track_tags("")
    actual_dur = float(primary_before.get("duration") or 0.0)
    input_is_comp = _input_is_compilation(primary_before)
    hint_album = _str_or_empty(primary_before.get("album"))
    hint_artist = _str_or_empty(primary_before.get("albumArtist") or primary_before.get("artist"))
    hint_title = _str_or_empty(primary_before.get("title"))
    hint_year = _int_or_zero(primary_before.get("year"))

    def score_for_recording(rel: dict[str, Any] | None) -> float:
        if _str_or_empty(primary_before.get("mbRecordingId")) == rec_id:
            return 99.0
        q_title = _str_or_empty(primary_before.get("title"))
        q_artist = _str_or_empty(primary_before.get("artist"))
        if not q_title:
            fn_hints = parse_filename_hints(
                primary_before.get("filename") or primary_before.get("path") or ""
            )
            if fn_hints:
                q_title = fn_hints[0].get("title", "")
                if not q_artist:
                    q_artist = fn_hints[0].get("artist", "")
        if q_title or q_artist:
            rel_is_comp = _release_is_compilation(rel) if rel else False
            rel_is_va = _release_has_various_artists(rel) if rel else False
            rel_primary, _ = _release_types(rel) if rel else ("", set())
            rel_status = _str_or_empty(rel.get("status")) if rel else ""
            rel_title = _str_or_empty(rel.get("title")) if rel else ""
            rel_year = _parse_year_from_date(rel.get("date")) if rel else 0
            return score_metadata_confidence(
                query_title=q_title,
                query_artist=q_artist,
                cand_title=rec_title,
                cand_artists=rec_artists,
                actual_dur=actual_dur,
                cand_dur=rec_dur,
                is_compilation=rel_is_comp,
                is_various_artists=rel_is_va,
                mb_search_score=100,
                input_is_compilation=input_is_comp,
                query_album=hint_album,
                cand_album=rel_title,
                query_year=hint_year,
                cand_year=rel_year,
                cand_primary_type=rel_primary,
                cand_status=rel_status,
                before=primary_before,
                release_data=rel,
                recording_id=rec_id,
                recording=rec,
            )
        if actual_dur > 0 and rec_dur > 0:
            return round(max(10.0, min(98.0, 50.0 + 48.0 * _duration_score(actual_dur, rec_dur))), 2)
        return 90.0

    releases = [
        r for r in (rec.get("releases") or []) if isinstance(r, dict) and _str_or_empty(r.get("id"))
    ]
    releases.sort(
        key=lambda r: _rank_mb_release(
            r,
            target_duration_sec=actual_dur,
            prefer_compilation=input_is_comp,
            hint_album=hint_album,
            hint_artist=hint_artist,
            hint_title=hint_title or rec_title,
            hint_year=hint_year,
            before=primary_before,
        ),
        reverse=True,
    )

    candidates: list[dict[str, Any]] = []
    if releases:
        seen_rel_ids: set[str] = set()
        for rel in releases:
            rid = _str_or_empty(rel.get("id"))
            if not rid or rid in seen_rel_ids:
                continue
            seen_rel_ids.add(rid)
            if len(before_list) > 1:
                cand = _build_release_candidate_for_files(
                    before_list=before_list,
                    release_data=rel,
                    path_template=path_template,
                    singleton_template=singleton_template,
                    data_source="MusicBrainz (ID)",
                    prefer_recording_id=rec_id,
                )
            else:
                conf = score_for_recording(rel)
                cand = _build_candidate_from_mb_release(
                    before=primary_before,
                    release_data=rel,
                    recording_id=rec_id,
                    rec_title=rec_title,
                    rec_artists=rec_artists,
                    rec_dur_sec=rec_dur,
                    confidence=conf,
                    data_source="MusicBrainz (ID)",
                    singleton_template=singleton_template,
                    recording=rec,
                )
            candidates.append(cand)
            if len(candidates) >= limit:
                break
    else:
        conf = score_for_recording(None)
        if len(before_list) <= 1:
            candidates.append(
                _build_candidate_from_mb_release(
                    before=primary_before,
                    release_data=None,
                    recording_id=rec_id,
                    rec_title=rec_title,
                    rec_artists=rec_artists,
                    rec_dur_sec=rec_dur,
                    confidence=conf,
                    data_source="MusicBrainz (ID)",
                    singleton_template=singleton_template,
                    recording=rec,
                )
            )
        else:
            synth_release = {
                "id": "",
                "title": "",
                "artist-credit": [{"artist": {"name": a}} for a in rec_artists],
                "media": [
                    {
                        "position": 1,
                        "track-count": 1,
                        "tracks": [
                            {
                                "position": 1,
                                "title": rec_title,
                                "length": int(round(rec_dur * 1000)) if rec_dur else 0,
                                "recording": {
                                    "id": rec_id,
                                    "title": rec_title,
                                    "length": int(round(rec_dur * 1000)) if rec_dur else 0,
                                    "artist-credit": [{"artist": {"name": a}} for a in rec_artists],
                                },
                            }
                        ],
                    }
                ],
            }
            cand = _build_release_candidate_for_files(
                before_list=before_list,
                release_data=synth_release,
                path_template=path_template,
                singleton_template=singleton_template,
                data_source="MusicBrainz (ID)",
                prefer_recording_id=rec_id,
            )
            cand["id"] = rec_id
            candidates.append(cand)

    return candidates


def _score_release_search_hit(
    rel: dict[str, Any],
    query_album: str,
    query_artist: str,
    file_count: int,
) -> float:
    mb_score = max(0.0, min(100.0, float(_int_or_zero(rel.get("score")))))
    rel_title = _str_or_empty(rel.get("title"))
    rel_artists = _extract_mb_artists(rel.get("artist-credit") or rel.get("artists") or [])

    sim_sum = 0.0
    weights = 0.0
    if query_album and rel_title:
        sim_sum += 0.45 * _string_similarity(query_album, rel_title)
        weights += 0.45
    if query_artist and rel_artists:
        sim_sum += 0.35 * _artist_similarity(query_artist, rel_artists)
        weights += 0.35

    if weights > 0.0:
        sim_pct = (sim_sum / weights) * 100.0
        conf = 0.55 * sim_pct + 0.45 * mb_score
    else:
        conf = mb_score * 0.92

    # Slight track-count proximity adjustment when matching multi-file batches.
    track_count = _int_or_zero(rel.get("track-count") or rel.get("track_count"))
    if track_count <= 0:
        for medium in rel.get("media") or []:
            if isinstance(medium, dict):
                track_count += _int_or_zero(medium.get("track-count") or medium.get("track_count"))
    if file_count > 1 and track_count > 0:
        diff = abs(file_count - track_count)
        if diff == 0:
            conf += 4.0
        elif diff <= 2:
            conf += 1.0
        elif diff > max(5, file_count):
            conf -= 8.0

    status = _str_or_empty(rel.get("status")).casefold()
    if status in ("bootleg", "pseudo-release"):
        conf -= 12.0

    input_is_va = _is_various_artists(query_artist)
    if not input_is_va:
        if _release_has_various_artists(rel):
            conf -= 15.0
        elif _release_is_compilation(rel):
            conf -= 8.0

    return round(max(0.0, min(99.0, conf)), 2)


def _search_releases_summary(
    lucene_q: str,
    limit: int,
    query_album: str,
    query_artist: str,
    file_count: int,
) -> list[dict[str, Any]]:
    data = _mb_get_json("release", params={"query": lucene_q, "limit": limit})
    if not data:
        return []

    candidates: list[dict[str, Any]] = []
    seen_ids: set[str] = set()
    for rel in data.get("releases") or []:
        if not isinstance(rel, dict):
            continue
        rel_id = _str_or_empty(rel.get("id"))
        if not rel_id or rel_id in seen_ids:
            continue
        seen_ids.add(rel_id)

        artists = _extract_mb_artists(rel.get("artist-credit") or rel.get("artists") or [])
        _, total_tracks, media_fmt = _flatten_release_tracks(rel)
        conf = _score_release_search_hit(rel, query_album, query_artist, file_count)
        dist = round(max(0.0, min(1.0, 1.0 - (conf / 100.0))), 4)

        candidates.append(
            {
                "id": rel_id,
                "dataSource": "MusicBrainz",
                "album": _str_or_empty(rel.get("title")),
                "artist": _join_artists(artists),
                "year": _parse_year_from_date(rel.get("date")),
                "country": _str_or_empty(rel.get("country")),
                "media": media_fmt,
                "label": _extract_release_label(rel),
                "trackCount": total_tracks,
                "confidence": conf,
                "distance": dist,
                "coverUrl": _cover_url_for_release(rel_id),
                "tracks": [],
            }
        )

    candidates.sort(key=lambda c: float(c.get("confidence", 0.0) or 0.0), reverse=True)
    return candidates[:limit]


def _search_recordings_interactive(
    lucene_q: str,
    limit: int,
    before: dict[str, Any],
    query_title: str,
    query_artist: str,
    singleton_template: str,
) -> list[dict[str, Any]]:
    data = _mb_get_json("recording", params={"query": lucene_q, "limit": limit})
    if not data:
        return []

    actual_dur = float(before.get("duration") or 0.0)
    input_is_comp = _input_is_compilation(before)
    hint_album = _str_or_empty(before.get("album"))
    hint_artist = _str_or_empty(before.get("albumArtist") or before.get("artist"))
    hint_year = _int_or_zero(before.get("year"))

    deduped: dict[tuple[str, str], dict[str, Any]] = {}
    for rec in data.get("recordings") or []:
        if not isinstance(rec, dict):
            continue
        rec_id = _str_or_empty(rec.get("id"))
        if not rec_id:
            continue

        rec_title = _str_or_empty(rec.get("title"))
        rec_artists = _extract_mb_artists(rec.get("artist-credit") or [])
        rec_dur = float(rec.get("length") or 0.0) / 1000.0 if rec.get("length") else 0.0
        mb_score = _int_or_zero(rec.get("score"))

        best_rel = select_best_release(
            list(rec.get("releases") or []),
            target_duration_sec=actual_dur,
            prefer_compilation=input_is_comp,
            hint_album=hint_album,
            hint_artist=query_artist or hint_artist,
            hint_title=query_title or rec_title,
            hint_year=hint_year,
            before=before,
        )
        rel_is_comp = _release_is_compilation(best_rel) if best_rel else False
        rel_is_va = _release_has_various_artists(best_rel) if best_rel else False
        rel_primary, _ = _release_types(best_rel) if best_rel else ("", set())
        rel_status = _str_or_empty(best_rel.get("status")) if best_rel else ""
        rel_title = _str_or_empty(best_rel.get("title")) if best_rel else ""
        rel_year = _parse_year_from_date(best_rel.get("date")) if best_rel else 0

        if query_title or query_artist:
            conf = score_metadata_confidence(
                query_title=query_title,
                query_artist=query_artist,
                cand_title=rec_title,
                cand_artists=rec_artists,
                actual_dur=actual_dur,
                cand_dur=rec_dur,
                is_compilation=rel_is_comp,
                is_various_artists=rel_is_va,
                mb_search_score=mb_score,
                input_is_compilation=input_is_comp,
                query_album=hint_album,
                cand_album=rel_title,
                query_year=hint_year,
                cand_year=rel_year,
                cand_primary_type=rel_primary,
                cand_status=rel_status,
                before=before,
                release_data=best_rel,
                recording_id=rec_id,
                recording=rec,
            )
        else:
            # Freeform query: combine MB Lucene score with duration proximity and release quality.
            base = max(0.0, min(1.0, float(mb_score) / 100.0))
            if actual_dur > 0 and rec_dur > 0:
                dur_sim = _duration_score(actual_dur, rec_dur)
                base = 0.70 * base + 0.30 * dur_sim
                diff = abs(actual_dur - rec_dur)
                if diff > 30.0:
                    base -= 0.20
                elif diff > 15.0:
                    base -= 0.08
                base *= _gross_length_mismatch_multiplier(actual_dur, rec_dur)
            _, id_conf_bonus, id_conf_mult, _ = _score_tier1_identifiers(
                before, best_rel, recording_id=rec_id, recording=rec
            )
            base = base * id_conf_mult + (id_conf_bonus / 100.0)
            if not input_is_comp:
                if rel_is_va:
                    base -= 0.12
                elif rel_is_comp:
                    base -= 0.06
            conf = round(max(0.0, min(98.5, base * 100.0)), 2)

        cand = _build_candidate_from_mb_release(
            before=before,
            release_data=best_rel,
            recording_id=rec_id,
            rec_title=rec_title,
            rec_artists=rec_artists,
            rec_dur_sec=rec_dur,
            confidence=conf,
            data_source="MusicBrainz",
            singleton_template=singleton_template,
            recording=rec,
        )
        key = (_str_or_empty(cand.get("id")), rec_id)
        existing = deduped.get(key)
        if existing is None or float(cand["confidence"]) > float(existing["confidence"]):
            deduped[key] = cand

    results = list(deduped.values())
    results.sort(key=lambda c: float(c.get("confidence", 0.0) or 0.0), reverse=True)
    return results[:limit]


def cmd_search(payload: dict[str, Any]) -> dict[str, Any]:
    """Run interactive MusicBrainz search or direct release/recording MBID lookup."""
    files = [str(f) for f in (payload.get("files") or []) if f]
    before_list = _normalize_search_before_tags(files, payload.get("currentTags"))
    path_template = _str_or_empty(payload.get("pathTemplate", "")) or DEFAULT_PATH_TEMPLATE
    singleton_template = (
        _str_or_empty(payload.get("singletonTemplate", "")) or DEFAULT_SINGLETON_TEMPLATE
    )

    raw_limit = _int_or_zero(payload.get("limit"))
    limit = max(1, min(25, raw_limit if raw_limit > 0 else 15))

    artist = _str_or_empty(payload.get("artist"))
    album = _str_or_empty(payload.get("album"))
    title = _str_or_empty(payload.get("title"))
    query = _str_or_empty(payload.get("query"))
    raw_release_id = _str_or_empty(payload.get("releaseId"))
    raw_recording_id = _str_or_empty(payload.get("recordingId"))

    resolved_release_id = ""
    resolved_recording_id = ""
    ambiguous_query_uuid = ""

    # Detect bare UUIDs or full MusicBrainz URLs across releaseId, recordingId, and query.
    if raw_release_id:
        kind, mbid = extract_mbid(raw_release_id)
        if mbid:
            if kind == "recording":
                resolved_recording_id = mbid
            else:
                resolved_release_id = mbid

    if raw_recording_id:
        kind, mbid = extract_mbid(raw_recording_id)
        if mbid:
            if kind == "release" and not resolved_release_id:
                resolved_release_id = mbid
            elif kind != "release" and not resolved_recording_id:
                resolved_recording_id = mbid

    if not resolved_release_id and not resolved_recording_id and query:
        kind, mbid = extract_mbid(query)
        if mbid:
            if kind == "release":
                resolved_release_id = mbid
            elif kind == "recording":
                resolved_recording_id = mbid
            else:
                ambiguous_query_uuid = mbid

    if resolved_release_id:
        cands = _lookup_release_by_id(
            release_id=resolved_release_id,
            before_list=before_list,
            path_template=path_template,
            singleton_template=singleton_template,
        )
        return {"candidates": cands}

    if resolved_recording_id:
        cands = _lookup_recording_by_id(
            recording_id=resolved_recording_id,
            before_list=before_list,
            limit=limit,
            path_template=path_template,
            singleton_template=singleton_template,
        )
        return {"candidates": cands}

    if ambiguous_query_uuid:
        cands = _lookup_release_by_id(
            release_id=ambiguous_query_uuid,
            before_list=before_list,
            path_template=path_template,
            singleton_template=singleton_template,
        )
        if not cands:
            cands = _lookup_recording_by_id(
                recording_id=ambiguous_query_uuid,
                before_list=before_list,
                limit=limit,
                path_template=path_template,
                singleton_template=singleton_template,
            )
        return {"candidates": cands}

    # Custom text search.
    if not any((artist, album, title, query)):
        return {"candidates": []}

    use_release_search = len(before_list) > 1 or (bool(album) and not bool(title))
    if use_release_search:
        lucene_q = _build_lucene_query(
            artist=artist,
            album=album,
            title=title,
            query=query,
            mode="release",
        )
        if not lucene_q:
            return {"candidates": []}
        cands = _search_releases_summary(
            lucene_q=lucene_q,
            limit=limit,
            query_album=album,
            query_artist=artist,
            file_count=len(before_list),
        )
        return {"candidates": cands}

    lucene_q = _build_lucene_query(
        artist=artist,
        album=album,
        title=title,
        query=query,
        mode="recording",
    )
    if not lucene_q:
        return {"candidates": []}

    primary_before = before_list[0] if before_list else _blank_track_tags("")
    cands = _search_recordings_interactive(
        lucene_q=lucene_q,
        limit=limit,
        before=primary_before,
        query_title=title,
        query_artist=artist,
        singleton_template=singleton_template,
    )
    return {"candidates": cands}


def _cover_art_candidate_urls(url: str) -> list[str]:
    from urllib.parse import urlparse

    parsed = urlparse(url)
    host = (parsed.hostname or "").strip().lower().rstrip(".")
    if host == "coverartarchive.org" and parsed.path.endswith("/front-250"):
        prefix = url[: -len("/front-250")]
        return [f"{prefix}/front-1200", f"{prefix}/front-500", url]
    return [url]


def _fetch_cover_art_single(url: str) -> bytes | None:
    if not url:
        return None
    if not _is_trusted_cover_url(url):
        print(f"warning: rejected untrusted cover art URL: {url}", file=sys.stderr)
        return None
    try:
        from urllib.parse import urljoin

        import requests

        headers = {"User-Agent": USER_AGENT}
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


def _fetch_cover_art(url: str) -> bytes | None:
    if not url:
        return None
    if not _is_trusted_cover_url(url):
        print(f"warning: rejected untrusted cover art URL: {url}", file=sys.stderr)
        return None
    for candidate_url in _cover_art_candidate_urls(url):
        art = _fetch_cover_art_single(candidate_url)
        if art:
            return art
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

    use_singleton = len(tracks) == 1
    tmpl = singleton_template if use_singleton else path_template

    raw_files = payload.get("files")
    allowed_files = set(raw_files) if raw_files is not None else None

    # Phase 0: Validate all tracks and planned destination paths before mutating any file.
    validated: list[tuple[str, dict[str, Any], str]] = []
    for track in tracks:
        src_path = _str_or_empty(track.get("path", ""))
        if not src_path:
            raise ValueError("track entry missing source path")
        if allowed_files is not None and src_path not in allowed_files:
            raise ValueError(f"track path not in allowed queue files: {src_path}")
        if not os.path.isfile(src_path):
            raise FileNotFoundError(f"audio file not found: {src_path}")
        planned_dest = ""
        if organize_files and target_dir:
            ext = os.path.splitext(src_path)[1]
            rel_path = render_path(tmpl, track, ext)
            planned_dest = _safe_dest_path(target_dir, rel_path)
        validated.append((src_path, track, planned_dest))

    art_bytes = _fetch_cover_art(cover_url) if (fetch_art and cover_url) else None

    # Phase 1: Write tags (and cover art) to all files in-place before moving anything.
    for src_path, track, _ in validated:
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

        mb_rg = _str_or_empty(track.get("mbReleaseGroupId", ""))
        if mb_rg and hasattr(mf, "mb_releasegroupid"):
            mf.mb_releasegroupid = mb_rg

        isrc = _str_or_empty(track.get("isrc", ""))
        if isrc and hasattr(mf, "isrc"):
            mf.isrc = isrc

        barcode = _str_or_empty(track.get("barcode", ""))
        if barcode and hasattr(mf, "barcode"):
            mf.barcode = barcode

        catnum = _str_or_empty(track.get("catalognum") or track.get("catalogNumber") or "")
        if catnum and hasattr(mf, "catalognum"):
            mf.catalognum = catnum

        label = _str_or_empty(track.get("label", ""))
        if label and hasattr(mf, "label"):
            mf.label = label

        if art_bytes:
            mf.images = [Image(data=art_bytes, desc="Cover", type=ImageType.front)]

        mf.save()

    # Phase 2: Move/organize files with rollback on failure so partial moves never corrupt paths.
    applied_paths: list[str] = []
    moved: list[dict[str, str]] = []
    cleanup_dirs: list[str] = []

    if organize_files and target_dir:
        completed_moves: list[tuple[str, str]] = []
        try:
            for src_path, _, planned_dest in validated:
                final_path = os.path.abspath(src_path)
                abs_dest = _unique_dest_path(final_path, planned_dest)
                if os.path.normcase(final_path) != os.path.normcase(abs_dest):
                    os.makedirs(os.path.dirname(abs_dest), exist_ok=True)
                    old_dir = os.path.dirname(final_path)
                    shutil.move(final_path, abs_dest)
                    completed_moves.append((final_path, abs_dest))
                    moved.append({"from": final_path, "to": abs_dest})
                    cleanup_dirs.append(old_dir)
                    final_path = abs_dest
                applied_paths.append(final_path)
        except Exception:
            for orig_path, moved_path in reversed(completed_moves):
                try:
                    os.makedirs(os.path.dirname(orig_path), exist_ok=True)
                    shutil.move(moved_path, orig_path)
                except Exception as rb_exc:
                    print(
                        f"warning: rollback failed moving {moved_path} -> {orig_path}: {rb_exc}",
                        file=sys.stderr,
                    )
            raise

        for d in cleanup_dirs:
            _cleanup_empty_dirs(d, target_dir)
    else:
        for src_path, _, _ in validated:
            applied_paths.append(os.path.abspath(src_path))

    return {
        "appliedPaths": applied_paths,
        "moved": moved,
    }


def main() -> int:
    if len(sys.argv) < 2:
        print("usage: helper.py <identify|search|apply>", file=sys.stderr)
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
            elif command == "search":
                result = cmd_search(payload)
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
