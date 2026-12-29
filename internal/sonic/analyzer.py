#!/usr/bin/env python3
"""Onzoku Sonic Analyzer (v3).

Decodes audio via ffmpeg (3x30s multi-segment sampling at 20%/50%/80% for tracks
longer than 120s, or a centered up-to-90s slice for shorter tracks) and extracts
a 128-dimensional block-normalized acoustic embedding along with mood, energy,
brightness, and BPM estimates using only numpy and scipy.

Embedding layout (128 dims, 5 block-normalized perceptual families):
  - Timbre (48 dims, weight 0.38):
      MFCC c1..c13 mean (13), std (13), 9-frame regression delta-MFCC std (13),
      9-frame regression delta2-MFCC c1..c6 std (6),
      2-second texture-window MFCC c1..c3 IQR (p90-p10) (3).
  - Spectral Texture & Contrast (24 dims, weight 0.22):
      7-band octave spectral contrast mean (7) + std (7),
      centroid mean/std/2s-IQR (3), bandwidth mean/std/2s-IQR (3),
      log-flatness mean/std/2s-IQR (3), spectral flux mean (1).
  - Key-Invariant Harmony & Tonality (24 dims, weight 0.16):
      4096-pt FFT chroma -> 6-lag circular chroma autocorrelation (6),
      Tonnetz 3-circle mean magnitudes (3) + temporal stds (3) + 2s-IQRs (3),
      Krumhansl-Schmuckler key strength (1), major/minor mode score (1), key clarity (1),
      chroma entropy (1), chroma flux mean/std (2),
      harmonic-to-percussive ratio (1), low-to-high energy ratio (1), mid energy ratio (1).
  - Rhythm, Tempo & Groove (18 dims, weight 0.15):
      3-band onset envelope mean/std/IQR (9),
      6-band tempogram periodicity profile (6),
      beat regularity (1), onset peakiness / pulse clarity (1),
      percussive onset balance (1).
  - Dynamics & Energy Envelope (14 dims, weight 0.09):
      raw log-RMS mean/std (2), dynamic range log10(p95/p10) (1), 2s-window RMS IQR (1),
      crest factor median/std (2), ZCR mean/std/2s-IQR (3),
      rolloff mean/std/2s-IQR (3), sub-bass ratio (1), high-presence ratio (1).

Usage:
    analyzer.py <audio_file_path> [duration_seconds]
    analyzer.py --batch   (reads JSON array of {"id", "path", "duration"} on stdin)
    analyzer.py --worker  (persistent JSON-lines worker reading {"path", "duration"} on stdin)
"""

from __future__ import annotations

import json
import math
import subprocess
import sys
from typing import Any

import numpy as np
from scipy.fft import dct, rfft, rfftfreq
from scipy.ndimage import median_filter
from scipy.signal import get_window

SAMPLE_RATE = 22050
SLICE_SECONDS = 90.0
SEGMENT_SECONDS = 30.0
MULTI_SEG_MIN_DURATION = 120.0
FRAME_SIZE = 2048
CHROMA_FFT_SIZE = 4096
HOP_SIZE = 512
N_MELS = 40
N_MFCC = 13  # c1..c13 (c0 dropped)
N_CHROMA = 12
N_CONTRAST_BANDS = 7
EMBEDDING_DIMS = 128

# 2-second texture pooling window (43.066 frames/sec -> ~86 frames, 50% hop)
TEX_WIN_FRAMES = max(8, int(round(2.0 * SAMPLE_RATE / HOP_SIZE)))
TEX_HOP_FRAMES = max(4, TEX_WIN_FRAMES // 2)

# Krumhansl-Schmuckler tonal key profiles (C major and C minor, zero-mean unit-norm)
_KS_MAJOR = np.array(
    [6.35, 2.23, 3.48, 2.33, 4.38, 4.09, 2.52, 5.19, 2.39, 3.66, 2.29, 2.88],
    dtype=np.float64,
)
_KS_MINOR = np.array(
    [6.33, 2.68, 3.52, 5.38, 2.60, 3.53, 2.54, 4.75, 3.98, 2.69, 3.34, 3.17],
    dtype=np.float64,
)


def _build_ks_profiles() -> tuple[np.ndarray, np.ndarray]:
    maj = _KS_MAJOR - np.mean(_KS_MAJOR)
    maj /= np.linalg.norm(maj) + 1e-12
    min_ = _KS_MINOR - np.mean(_KS_MINOR)
    min_ /= np.linalg.norm(min_) + 1e-12
    maj_rot = np.stack([np.roll(maj, k) for k in range(N_CHROMA)], axis=0)
    min_rot = np.stack([np.roll(min_, k) for k in range(N_CHROMA)], axis=0)
    return maj_rot, min_rot


_KS_MAJOR_PROFILES, _KS_MINOR_PROFILES = _build_ks_profiles()

# 9-frame linear regression (Savitzky-Golay first-derivative) weights: k / sum(j^2) for k=-4..4
_DELTA_HALF_WIDTH = 4
_DELTA_K = np.arange(-_DELTA_HALF_WIDTH, _DELTA_HALF_WIDTH + 1, dtype=np.float64)
_DELTA_WEIGHTS = _DELTA_K / float(np.sum(_DELTA_K * _DELTA_K))


def probe_duration(path: str) -> float:
    """Return audio duration in seconds via ffprobe, or 0.0 on failure."""
    try:
        proc = subprocess.run(
            [
                "ffprobe",
                "-v",
                "error",
                "-show_entries",
                "format=duration",
                "-of",
                "default=noprint_wrappers=1:nokey=1",
                path,
            ],
            capture_output=True,
            text=True,
            timeout=15,
            check=False,
        )
        if proc.returncode == 0:
            val = float(proc.stdout.strip())
            if math.isfinite(val) and val > 0:
                return val
    except Exception:
        pass
    return 0.0


def _decode_segment(path: str, start_sec: float, seg_seconds: float) -> np.ndarray:
    """Decode a single segment of mono float32 PCM via ffmpeg."""
    cmd = [
        "ffmpeg",
        "-v",
        "error",
        "-nostdin",
        "-threads",
        "1",
    ]
    if start_sec > 0.0:
        cmd.extend(["-ss", f"{start_sec:.3f}"])
    cmd.extend([
        "-t",
        f"{seg_seconds:.1f}",
        "-i",
        path,
        "-threads",
        "1",
        "-ac",
        "1",
        "-ar",
        str(SAMPLE_RATE),
        "-f",
        "f32le",
        "pipe:1",
    ])

    proc = subprocess.run(cmd, capture_output=True, timeout=60, check=False)
    if proc.returncode != 0:
        err = proc.stderr.decode("utf-8", errors="replace").strip()
        raise RuntimeError(f"ffmpeg decode failed: {err or proc.returncode}")

    samples = np.frombuffer(proc.stdout, dtype=np.float32)
    if samples.size == 0:
        raise RuntimeError("decoded audio is empty")

    if not np.all(np.isfinite(samples)):
        samples = np.nan_to_num(samples, nan=0.0, posinf=0.0, neginf=0.0)
    return samples


def decode_audio(path: str, duration: float = 0.0) -> np.ndarray:
    """Decode mono float32 PCM.

    For tracks > 120s, decodes 3x30s segments centered at 20%, 50%, and 80% of
    duration and concatenates them so intro/verse/chorus/bridge/outro textures
    are all represented. Falls back to a single centered 90s slice for shorter
    tracks or unknown duration.
    """
    if duration <= 0:
        duration = probe_duration(path)

    if duration > MULTI_SEG_MIN_DURATION:
        segments: list[np.ndarray] = []
        last_err: Exception | None = None
        for frac in (0.20, 0.50, 0.80):
            start_sec = max(0.0, min(duration - SEGMENT_SECONDS, duration * frac - SEGMENT_SECONDS * 0.5))
            try:
                seg = _decode_segment(path, start_sec, SEGMENT_SECONDS)
                if seg.size > 0:
                    segments.append(seg)
            except Exception as exc:
                last_err = exc
        if segments:
            return np.concatenate(segments)
        if last_err is not None:
            raise last_err

    start_sec = max(0.0, (duration - SLICE_SECONDS) / 2.0) if duration > SLICE_SECONDS else 0.0
    return _decode_segment(path, start_sec, SLICE_SECONDS)


def hz_to_mel(hz: np.ndarray | float) -> np.ndarray | float:
    return 2595.0 * np.log10(1.0 + np.asarray(hz, dtype=np.float64) / 700.0)


def mel_to_hz(mel: np.ndarray | float) -> np.ndarray | float:
    return 700.0 * (10.0 ** (np.asarray(mel, dtype=np.float64) / 2595.0) - 1.0)


def build_mel_filterbank(
    sr: int,
    n_fft: int,
    n_mels: int,
    fmin: float = 30.0,
    fmax: float | None = None,
) -> np.ndarray:
    """Build a Slaney-normalized triangular mel filterbank of shape (n_mels, n_fft // 2 + 1)."""
    if fmax is None:
        fmax = sr / 2.0
    freqs = rfftfreq(n_fft, d=1.0 / sr)
    mel_points = np.linspace(hz_to_mel(fmin), hz_to_mel(fmax), n_mels + 2)
    hz_points = mel_to_hz(mel_points)

    fb = np.zeros((n_mels, freqs.size), dtype=np.float64)
    for m in range(n_mels):
        f_left, f_center, f_right = hz_points[m], hz_points[m + 1], hz_points[m + 2]
        if f_center > f_left:
            up = (freqs - f_left) / (f_center - f_left)
            fb[m] = np.where((freqs >= f_left) & (freqs <= f_center), up, fb[m])
        if f_right > f_center:
            down = (f_right - freqs) / (f_right - f_center)
            fb[m] = np.where((freqs > f_center) & (freqs <= f_right), down, fb[m])
    enorm = 2.0 / np.maximum(hz_points[2 : n_mels + 2] - hz_points[:n_mels], 1e-9)
    fb *= enorm[:, np.newaxis]
    return fb


def build_chroma_filterbank(sr: int, n_fft: int, n_chroma: int = 12) -> np.ndarray:
    """Map FFT bins (55 Hz .. 4200 Hz) onto 12 pitch classes with Gaussian octave weighting."""
    freqs = rfftfreq(n_fft, d=1.0 / sr)
    cb = np.zeros((n_chroma, freqs.size), dtype=np.float64)
    valid = (freqs >= 55.0) & (freqs <= 4200.0)
    valid_freqs = freqs[valid]
    valid_indices = np.nonzero(valid)[0]
    midi = 69.0 + 12.0 * np.log2(np.maximum(valid_freqs, 1e-9) / 440.0)
    # Emphasize musical mid-range octaves (centered around ~440 Hz / MIDI 69)
    oct_weight = np.exp(-0.5 * ((midi - 69.0) / 24.0) ** 2)
    pitch_class = np.mod(np.round(midi).astype(int), n_chroma)
    for idx, pc, w in zip(valid_indices, pitch_class, oct_weight):
        cb[pc, idx] += w
    row_sums = cb.sum(axis=1, keepdims=True)
    cb = np.divide(cb, np.maximum(row_sums, 1e-9))
    return cb


def build_contrast_bands(sr: int, n_fft: int) -> list[np.ndarray]:
    """Precompute FFT bin index arrays for 7 octave spectral contrast bands."""
    freqs = rfftfreq(n_fft, d=1.0 / sr)
    edges = [30.0, 200.0, 400.0, 800.0, 1600.0, 3200.0, 6400.0, sr / 2.0]
    bands: list[np.ndarray] = []
    for i in range(N_CONTRAST_BANDS):
        lo, hi = edges[i], edges[i + 1]
        if i == N_CONTRAST_BANDS - 1:
            idx = np.nonzero((freqs >= lo) & (freqs <= hi))[0]
        else:
            idx = np.nonzero((freqs >= lo) & (freqs < hi))[0]
        bands.append(idx)
    return bands


def build_tonnetz_basis() -> np.ndarray:
    """Build Harte et al. (2006) 6x12 Tonnetz projection matrix (fifths, minor 3rds, major 3rds)."""
    k = np.arange(N_CHROMA, dtype=np.float64)
    basis = np.zeros((6, N_CHROMA), dtype=np.float64)
    basis[0] = np.sin(k * (7.0 * math.pi / 6.0))
    basis[1] = np.cos(k * (7.0 * math.pi / 6.0))
    basis[2] = np.sin(k * (3.0 * math.pi / 2.0))
    basis[3] = np.cos(k * (3.0 * math.pi / 2.0))
    basis[4] = 0.5 * np.sin(k * (2.0 * math.pi / 3.0))
    basis[5] = 0.5 * np.cos(k * (2.0 * math.pi / 3.0))
    return basis


_MEL_FB = build_mel_filterbank(SAMPLE_RATE, FRAME_SIZE, N_MELS)
_CHROMA_FB_4096 = build_chroma_filterbank(SAMPLE_RATE, CHROMA_FFT_SIZE, N_CHROMA)
_CONTRAST_BANDS = build_contrast_bands(SAMPLE_RATE, FRAME_SIZE)
_TONNETZ_BASIS = build_tonnetz_basis()
_WINDOW = get_window("hann", FRAME_SIZE, fftbins=True).astype(np.float64)
_CHROMA_WINDOW = get_window("hann", CHROMA_FFT_SIZE, fftbins=True).astype(np.float64)
_FREQS = rfftfreq(FRAME_SIZE, d=1.0 / SAMPLE_RATE)

# Precomputed frequency masks for multi-band energy ratios
_MASK_SUBBASS = (_FREQS >= 20.0) & (_FREQS < 100.0)
_MASK_LOW = (_FREQS >= 30.0) & (_FREQS < 250.0)
_MASK_MID = (_FREQS >= 250.0) & (_FREQS < 2000.0)
_MASK_HIGH = _FREQS >= 2000.0
_MASK_PRESENCE = _FREQS >= 4000.0


def _block_normalize(vec: np.ndarray, weight: float) -> np.ndarray:
    """Sanitize, L2-normalize a feature block, and scale by sqrt(weight)."""
    v = np.nan_to_num(vec.astype(np.float64, copy=False), nan=0.0, posinf=0.0, neginf=0.0)
    norm = float(np.linalg.norm(v))
    if norm > 1e-12:
        v = v / norm
    return v * math.sqrt(weight)


def compute_regression_delta(feat: np.ndarray) -> np.ndarray:
    """Compute 9-frame linear regression (Savitzky-Golay) delta along axis 0."""
    n_frames = feat.shape[0]
    if n_frames < 3:
        return np.zeros_like(feat)
    hw = _DELTA_HALF_WIDTH
    padded = np.pad(feat, ((hw, hw), (0, 0)), mode="edge")
    out = np.zeros_like(feat, dtype=np.float64)
    for idx, w in enumerate(_DELTA_WEIGHTS):
        if w != 0.0:
            out += w * padded[idx : idx + n_frames]
    return out


def texture_window_iqr_1d(arr: np.ndarray) -> float:
    """Compute p90 - p10 spread across 2-second texture-window means of a 1D series."""
    n = arr.size
    if n < 4:
        return 0.0
    if n >= TEX_WIN_FRAMES:
        n_wins = 1 + (n - TEX_WIN_FRAMES) // TEX_HOP_FRAMES
        if n_wins >= 3:
            stride = arr.strides[0]
            wins = np.lib.stride_tricks.as_strided(
                arr,
                shape=(n_wins, TEX_WIN_FRAMES),
                strides=(TEX_HOP_FRAMES * stride, stride),
            )
            win_means = np.mean(wins, axis=1)
            return float(np.percentile(win_means, 90) - np.percentile(win_means, 10))
    return float(np.percentile(arr, 90) - np.percentile(arr, 10))


def texture_window_iqr_2d(mat: np.ndarray) -> np.ndarray:
    """Compute p90 - p10 spread across 2-second texture-window means per column of a 2D array."""
    n, cols = mat.shape
    if n < 4:
        return np.zeros(cols, dtype=np.float64)
    if n >= TEX_WIN_FRAMES:
        n_wins = 1 + (n - TEX_WIN_FRAMES) // TEX_HOP_FRAMES
        if n_wins >= 3:
            s0, s1 = mat.strides
            wins = np.lib.stride_tricks.as_strided(
                mat,
                shape=(n_wins, TEX_WIN_FRAMES, cols),
                strides=(TEX_HOP_FRAMES * s0, s0, s1),
            )
            win_means = np.mean(wins, axis=1)
            return np.percentile(win_means, 90, axis=0) - np.percentile(win_means, 10, axis=0)
    return np.percentile(mat, 90, axis=0) - np.percentile(mat, 10, axis=0)


def compute_spectral_contrast(spec: np.ndarray) -> tuple[np.ndarray, np.ndarray]:
    """Compute 7-band octave spectral contrast (peak - valley in log-magnitude)."""
    n_frames = spec.shape[0]
    contrast = np.zeros((n_frames, N_CONTRAST_BANDS), dtype=np.float64)
    for b, idx in enumerate(_CONTRAST_BANDS):
        if idx.size == 0:
            continue
        sub = np.sort(spec[:, idx], axis=1)
        q = max(1, int(round(0.2 * idx.size)))
        valley = np.mean(sub[:, :q], axis=1) + 1e-8
        peak = np.mean(sub[:, -q:], axis=1) + 1e-8
        contrast[:, b] = np.log10(peak / valley)
    return np.mean(contrast, axis=0), np.std(contrast, axis=0)


def compute_krumhansl_key_features(chroma_mean: np.ndarray) -> tuple[float, float, float]:
    """Compute key-invariant Krumhansl-Schmuckler key strength, major/minor mode score, and key clarity."""
    c = chroma_mean - float(np.mean(chroma_mean))
    c_norm = float(np.linalg.norm(c))
    if c_norm <= 1e-9:
        return 0.0, 0.0, 0.0
    c_unit = c / c_norm
    maj_corrs = _KS_MAJOR_PROFILES @ c_unit
    min_corrs = _KS_MINOR_PROFILES @ c_unit
    best_maj = float(np.max(maj_corrs))
    best_min = float(np.max(min_corrs))
    all_corrs = np.sort(np.concatenate([maj_corrs, min_corrs]))
    key_strength = max(best_maj, best_min)
    mode_score = best_maj - best_min
    key_clarity = float(all_corrs[-1] - all_corrs[-2]) if all_corrs.size >= 2 else 0.0
    return key_strength, mode_score, key_clarity


def compute_rhythm_features(log_mel: np.ndarray) -> tuple[float, float, float, np.ndarray, np.ndarray]:
    """Estimate BPM, beat regularity, onset peakiness, 3-band onset stats (9), and 6-band tempogram (6)."""
    n_frames = log_mel.shape[0]
    empty_bands = np.zeros(9, dtype=np.float64)
    empty_tempo = np.zeros(6, dtype=np.float64)
    if n_frames < 12:
        return 100.0, 0.0, 0.0, empty_bands, empty_tempo

    # Positive half-wave rectified spectral flux per mel band
    flux = np.maximum(np.diff(log_mel, axis=0), 0.0)

    # Split 40 mel bands into low (0..10), mid (10..26), high (26..40)
    low_onset = np.mean(flux[:, :10], axis=1)
    mid_onset = np.mean(flux[:, 10:26], axis=1)
    high_onset = np.mean(flux[:, 26:], axis=1)
    band_stats = np.array(
        [
            float(np.mean(low_onset)),
            float(np.std(low_onset)),
            float(np.percentile(low_onset, 90) - np.percentile(low_onset, 10)),
            float(np.mean(mid_onset)),
            float(np.std(mid_onset)),
            float(np.percentile(mid_onset, 90) - np.percentile(mid_onset, 10)),
            float(np.mean(high_onset)),
            float(np.std(high_onset)),
            float(np.percentile(high_onset, 90) - np.percentile(high_onset, 10)),
        ],
        dtype=np.float64,
    )

    onset = np.mean(flux, axis=1)
    med = float(np.median(onset)) + 1e-6
    p95 = float(np.percentile(onset, 95))
    peakiness = float(np.clip((p95 / med - 1.0) / 8.0, 0.0, 1.0))

    onset_centered = onset - float(np.mean(onset))
    std = float(np.std(onset_centered))
    if std < 1e-9:
        return 90.0, 0.0, peakiness, band_stats, empty_tempo
    onset_norm = onset_centered / std

    n = onset_norm.size
    ac = np.correlate(onset_norm, onset_norm, mode="full")[n - 1 :]
    if ac[0] <= 1e-9:
        return 90.0, 0.0, peakiness, band_stats, empty_tempo
    ac = ac / ac[0]

    frames_per_sec = SAMPLE_RATE / HOP_SIZE
    min_bpm, max_bpm = 60.0, 195.0
    min_lag = max(1, int(round(frames_per_sec * 60.0 / max_bpm)))
    max_lag = min(ac.size - 1, int(round(frames_per_sec * 60.0 / min_bpm)))
    if max_lag <= min_lag:
        return 100.0, 0.0, peakiness, band_stats, empty_tempo

    # 6-band tempogram profile (max positive autocorrelation in each BPM band)
    tempo_edges = [(60.0, 75.0), (75.0, 95.0), (95.0, 115.0), (115.0, 135.0), (135.0, 160.0), (160.0, 195.0)]
    tempogram = np.zeros(6, dtype=np.float64)
    for i, (b_lo, b_hi) in enumerate(tempo_edges):
        l_lo = max(1, int(round(frames_per_sec * 60.0 / b_hi)))
        l_hi = min(ac.size - 1, int(round(frames_per_sec * 60.0 / b_lo)))
        if l_hi >= l_lo:
            tempogram[i] = float(np.clip(np.max(ac[l_lo : l_hi + 1]), 0.0, 1.0))

    # Harmonic-comb weighted BPM estimation (reduces octave errors)
    lags = np.arange(min_lag, max_lag + 1, dtype=np.int64)
    bpms = 60.0 * frames_per_sec / lags.astype(np.float64)
    region = np.maximum(ac[lags], 0.0)
    comb = region.copy()
    for mult, w in ((2, 0.35), (3, 0.15)):
        hlags = lags * mult
        valid_h = hlags < ac.size
        comb[valid_h] += w * np.maximum(ac[hlags[valid_h]], 0.0)

    prior = np.exp(-0.5 * ((np.log2(bpms / 118.0)) / 0.80) ** 2)
    weighted = comb * prior

    best_idx = int(np.argmax(weighted))
    best_lag = int(lags[best_idx])
    bpm = float(60.0 * frames_per_sec / best_lag)
    regularity = float(np.clip(region[best_idx], 0.0, 1.0))
    return bpm, regularity, peakiness, band_stats, tempogram


def classify_mood(
    energy: float,
    brightness: float,
    bpm: float,
    flatness: float,
    onset_reg: float,
    rms_std: float,
) -> str:
    """Classify primary mood into one of 8 canonical labels."""
    if energy < 0.22 and onset_reg < 0.28:
        return "ambient"
    if energy >= 0.65 and brightness >= 0.32 and bpm >= 115.0:
        return "energetic"
    if energy >= 0.62 and (brightness < 0.32 or flatness >= 0.22 or rms_std >= 0.08):
        return "intense"
    if energy >= 0.42 and brightness >= 0.30 and bpm >= 100.0 and onset_reg >= 0.25:
        return "upbeat"
    if brightness < 0.18 and energy >= 0.22:
        return "dark"
    if flatness < 0.08 and energy < 0.55 and brightness >= 0.18 and brightness <= 0.40:
        return "acoustic"
    if energy < 0.42 and bpm < 105.0 and brightness < 0.28:
        return "melancholic"
    return "chill"


def analyze_samples(samples: np.ndarray) -> dict[str, Any]:
    """Compute the 128-dim acoustic embedding and scalar audio descriptors."""
    if samples.size < CHROMA_FFT_SIZE:
        samples = np.pad(samples, (0, CHROMA_FFT_SIZE - samples.size))

    # Measure raw loudness/dynamics BEFORE RMS normalization
    n_frames = 1 + (samples.size - FRAME_SIZE) // HOP_SIZE
    stride = samples.strides[0]
    raw_frames = np.lib.stride_tricks.as_strided(
        samples,
        shape=(n_frames, FRAME_SIZE),
        strides=(HOP_SIZE * stride, stride),
    ).astype(np.float64, copy=False)

    raw_rms = np.sqrt(np.mean(raw_frames * raw_frames, axis=1) + 1e-12)
    raw_peak = np.max(np.abs(raw_frames), axis=1) + 1e-12
    rms_mean = float(np.mean(raw_rms))
    rms_std = float(np.std(raw_rms))
    rms_p95 = float(np.percentile(raw_rms, 95))
    rms_p10 = float(np.percentile(raw_rms, 10))
    dynamic_range = math.log10((rms_p95 + 1e-6) / (rms_p10 + 1e-6))
    crest_frames = np.minimum(raw_peak / (raw_rms + 1e-6), 15.0)
    crest_median = float(np.median(crest_frames))
    crest_std = float(np.std(crest_frames))

    # Loudness-normalize waveform to target RMS = 0.1 so timbre isn't skewed by mastering volume
    global_rms = float(np.sqrt(np.mean(samples.astype(np.float64) ** 2) + 1e-12))
    if global_rms > 1e-5:
        norm_samples = (samples.astype(np.float64) * (0.1 / global_rms)).astype(np.float64)
    else:
        norm_samples = samples.astype(np.float64)

    n_stride = norm_samples.strides[0]
    frames = np.lib.stride_tricks.as_strided(
        norm_samples,
        shape=(n_frames, FRAME_SIZE),
        strides=(HOP_SIZE * n_stride, n_stride),
    )

    # Active-frame mask (ignore near-silent intros/outros/pauses when computing timbre & harmony)
    frame_rms = np.sqrt(np.mean(frames * frames, axis=1) + 1e-12)
    rms_thresh = max(1e-4, float(np.median(frame_rms)) * 0.12)
    active = frame_rms >= rms_thresh
    if int(np.sum(active)) < max(8, n_frames // 10):
        active = np.ones(n_frames, dtype=bool)

    signs = np.signbit(frames)
    zcr = np.mean(signs[:, 1:] != signs[:, :-1], axis=1)

    # 2048-pt STFT magnitude and power spectra
    windowed = frames * _WINDOW[np.newaxis, :]
    spec = np.abs(rfft(windowed, axis=1))
    power = spec * spec
    mag_sum = np.sum(spec, axis=1) + 1e-12

    # 1) Block 1: Timbre via MFCC c1..c13 + 9-frame regression delta/delta2 + 2s texture IQR (48 dims, weight 0.38)
    mel_spec = power @ _MEL_FB.T
    log_mel = np.log(mel_spec + 1e-6)
    mfcc_all = dct(log_mel, type=2, axis=1, norm="ortho")[:, 1 : N_MFCC + 1]  # drop c0

    mfcc_active = mfcc_all[active]
    mfcc_mean = np.mean(mfcc_active, axis=0)
    mfcc_std = np.std(mfcc_active, axis=0)

    delta1_all = compute_regression_delta(mfcc_all)
    delta2_all = compute_regression_delta(delta1_all)
    delta1_active = delta1_all[active]
    delta2_active = delta2_all[active]
    delta1_std = np.std(delta1_active, axis=0)
    delta2_std_6 = np.std(delta2_active[:, :6], axis=0)
    tex_mfcc_iqr_3 = texture_window_iqr_2d(mfcc_active[:, :3])

    timbre_raw = np.concatenate([
        mfcc_mean / 15.0,
        mfcc_std / 8.0,
        delta1_std / 2.5,
        delta2_std_6 / 1.5,
        tex_mfcc_iqr_3 / 10.0,
    ])
    timbre_block = _block_normalize(timbre_raw, 0.38)

    # 2) Block 2: Spectral Texture & Contrast (24 dims, weight 0.22)
    spec_active = spec[active]
    power_active = power[active]
    mag_sum_active = mag_sum[active]

    contrast_mean, contrast_std = compute_spectral_contrast(spec_active)

    nyquist = SAMPLE_RATE / 2.0
    centroid = (spec_active @ _FREQS) / mag_sum_active
    centroid_norm = centroid / nyquist

    diff_sq = (_FREQS[np.newaxis, :] - centroid[:, np.newaxis]) ** 2
    bandwidth = np.sqrt(np.sum(spec_active * diff_sq, axis=1) / mag_sum_active + 1e-12)
    bandwidth_norm = bandwidth / nyquist

    geo_mean = np.exp(np.mean(np.log(power_active + 1e-12), axis=1))
    arith_mean = np.mean(power_active, axis=1) + 1e-12
    flatness = np.clip(geo_mean / arith_mean, 0.0, 1.0)
    log_flatness_frames = np.log10(flatness + 1e-4) / 4.0  # approx [-1, 0]

    # Normalized spectral flux across active frames
    if spec_active.shape[0] > 1:
        spec_norm = spec_active / mag_sum_active[:, np.newaxis]
        spec_flux_mean = float(np.mean(np.linalg.norm(np.diff(spec_norm, axis=0), axis=1)))
    else:
        spec_flux_mean = 0.0

    texture_raw = np.concatenate([
        contrast_mean / 2.5,
        contrast_std / 1.0,
        np.array(
            [
                float(np.mean(centroid_norm)) * 2.0,
                float(np.std(centroid_norm)) * 4.0,
                texture_window_iqr_1d(centroid_norm) * 4.0,
                float(np.mean(bandwidth_norm)) * 2.0,
                float(np.std(bandwidth_norm)) * 4.0,
                texture_window_iqr_1d(bandwidth_norm) * 4.0,
                float(np.mean(log_flatness_frames)),
                float(np.std(log_flatness_frames)) * 3.0,
                texture_window_iqr_1d(log_flatness_frames) * 3.0,
                spec_flux_mean * 10.0,
            ],
            dtype=np.float64,
        ),
    ])
    texture_block = _block_normalize(texture_raw, 0.22)

    # 3) Block 3: Key-Invariant Harmony & Tonality via 4096-pt FFT Chroma (24 dims, weight 0.16)
    n_chroma_frames = 1 + (norm_samples.size - CHROMA_FFT_SIZE) // HOP_SIZE
    chroma_frames = np.lib.stride_tricks.as_strided(
        norm_samples,
        shape=(n_chroma_frames, CHROMA_FFT_SIZE),
        strides=(HOP_SIZE * n_stride, n_stride),
    )
    chroma_active = active[:n_chroma_frames]
    if int(np.sum(chroma_active)) < max(4, n_chroma_frames // 10):
        chroma_active = np.ones(n_chroma_frames, dtype=bool)
    chroma_spec = np.abs(rfft(chroma_frames[chroma_active] * _CHROMA_WINDOW[np.newaxis, :], axis=1))
    chroma_power = chroma_spec * chroma_spec
    chroma = chroma_power @ _CHROMA_FB_4096.T
    chroma_norm = chroma / (np.sum(chroma, axis=1, keepdims=True) + 1e-12)
    chroma_mean = np.mean(chroma_norm, axis=0)

    # Circular autocorrelation lags 1..6 (transposition-invariant)
    chroma_centered = chroma_mean - np.mean(chroma_mean)
    chroma_var = float(np.sum(chroma_centered * chroma_centered)) + 1e-12
    chroma_ac = np.array(
        [float(np.sum(chroma_centered * np.roll(chroma_centered, lag)) / chroma_var) for lag in range(1, 7)],
        dtype=np.float64,
    )

    # Tonnetz projection (6D -> 3 circle magnitudes + 3 temporal stds + 3 2s-window IQRs)
    tonnetz = chroma_norm @ _TONNETZ_BASIS.T
    tonnetz_r = np.stack(
        [
            np.hypot(tonnetz[:, 0], tonnetz[:, 1]),
            np.hypot(tonnetz[:, 2], tonnetz[:, 3]),
            np.hypot(tonnetz[:, 4], tonnetz[:, 5]),
        ],
        axis=1,
    )
    tonnetz_mags = np.mean(tonnetz_r, axis=0)
    tonnetz_stds = np.array(
        [
            float(np.std(tonnetz[:, 0]) + np.std(tonnetz[:, 1])),
            float(np.std(tonnetz[:, 2]) + np.std(tonnetz[:, 3])),
            float(np.std(tonnetz[:, 4]) + np.std(tonnetz[:, 5])),
        ],
        dtype=np.float64,
    )
    tonnetz_tex_iqrs = texture_window_iqr_2d(tonnetz_r)

    # Krumhansl-Schmuckler key strength, major/minor mode score, and key clarity
    key_strength, mode_score, key_clarity = compute_krumhansl_key_features(chroma_mean)

    # Chroma entropy and temporal flux
    chroma_ent = float(-np.sum(chroma_mean * np.log(chroma_mean + 1e-12)) / math.log(N_CHROMA))
    if chroma_norm.shape[0] > 1:
        c_flux = np.linalg.norm(np.diff(chroma_norm, axis=0), axis=1)
        chroma_flux_mean = float(np.mean(c_flux))
        chroma_flux_std = float(np.std(c_flux))
    else:
        chroma_flux_mean = 0.0
        chroma_flux_std = 0.0

    # Harmonic-to-percussive ratio via median filtering on 40-band mel magnitude
    mel_mag = np.sqrt(np.maximum(mel_spec, 0.0))
    if mel_mag.shape[0] >= 17:
        harm_mel = median_filter(mel_mag, size=(17, 1))
        perc_mel = median_filter(mel_mag, size=(1, 9))
        h_energy = float(np.sum(harm_mel * harm_mel))
        p_energy = float(np.sum(perc_mel * perc_mel))
        hpr = h_energy / (h_energy + p_energy + 1e-12)
    else:
        hpr = 0.5

    # Spectral energy balance ratios
    total_pow = float(np.sum(power_active)) + 1e-12
    low_pow = float(np.sum(power_active[:, _MASK_LOW]))
    mid_pow = float(np.sum(power_active[:, _MASK_MID]))
    high_pow = float(np.sum(power_active[:, _MASK_HIGH]))
    low_high_ratio = math.log10((low_pow + 1e-9) / (high_pow + 1e-9)) / 3.0
    mid_ratio = mid_pow / total_pow

    harmony_raw = np.concatenate([
        chroma_ac,
        tonnetz_mags * 2.0,
        tonnetz_stds * 2.0,
        tonnetz_tex_iqrs * 3.0,
        np.array(
            [
                key_strength,
                mode_score * 2.0,
                key_clarity * 4.0,
                chroma_ent,
                chroma_flux_mean * 3.0,
                chroma_flux_std * 4.0,
                hpr * 2.0 - 1.0,
                low_high_ratio,
                mid_ratio * 2.0 - 1.0,
            ],
            dtype=np.float64,
        ),
    ])
    harmony_block = _block_normalize(harmony_raw, 0.16)

    # 4) Block 4: Rhythm, Tempo & Groove (18 dims, weight 0.15)
    bpm, onset_reg, peakiness, band_onset_stats, tempogram = compute_rhythm_features(log_mel)
    perc_balance = (1.0 - hpr) * 2.0 - 1.0
    rhythm_raw = np.concatenate([
        band_onset_stats / 1.5,
        tempogram * 1.5,
        np.array([onset_reg, peakiness, perc_balance], dtype=np.float64),
    ])
    rhythm_block = _block_normalize(rhythm_raw, 0.15)

    # 5) Block 5: Dynamics & Energy Envelope (14 dims, weight 0.09)
    cum_power = np.cumsum(power_active, axis=1)
    total_frame_power = cum_power[:, -1:] + 1e-12
    rolloff_idx = np.argmax(cum_power >= 0.85 * total_frame_power, axis=1)
    rolloff_norm = _FREQS[rolloff_idx] / nyquist

    sub_bass_ratio = float(np.sum(power_active[:, _MASK_SUBBASS]) / total_pow)
    high_presence_ratio = float(np.sum(power_active[:, _MASK_PRESENCE]) / total_pow)
    zcr_active = zcr[active]
    raw_log_rms = np.log10(raw_rms + 1e-4) / 4.0

    dynamics_raw = np.array(
        [
            math.log10(rms_mean + 1e-4) / 4.0,
            math.log10(rms_std + 1e-4) / 4.0,
            min(dynamic_range, 3.0) / 2.0,
            texture_window_iqr_1d(raw_log_rms) * 3.0,
            crest_median / 10.0,
            crest_std / 4.0,
            float(np.mean(zcr_active)) * 3.0,
            float(np.std(zcr_active)) * 5.0,
            texture_window_iqr_1d(zcr_active) * 5.0,
            float(np.mean(rolloff_norm)) * 1.5,
            float(np.std(rolloff_norm)) * 3.0,
            texture_window_iqr_1d(rolloff_norm) * 3.0,
            sub_bass_ratio * 3.0,
            high_presence_ratio * 3.0,
        ],
        dtype=np.float64,
    )
    dynamics_block = _block_normalize(dynamics_raw, 0.09)

    vec = np.concatenate([timbre_block, texture_block, harmony_block, rhythm_block, dynamics_block])
    assert vec.size == EMBEDDING_DIMS, f"expected {EMBEDDING_DIMS} dims, got {vec.size}"

    vec = np.nan_to_num(vec, nan=0.0, posinf=0.0, neginf=0.0)
    norm = float(np.linalg.norm(vec))
    if norm > 1e-12:
        vec = vec / norm

    # Summary descriptors (preserving calibrated [0..1] ranges and 8 canonical moods)
    energy = float(np.clip((rms_mean / 0.25) * 0.75 + onset_reg * 0.25, 0.0, 1.0))
    brightness = float(np.clip(float(np.mean(centroid_norm)) * 2.2, 0.0, 1.0))
    mean_flatness = float(np.mean(flatness))

    mood = classify_mood(
        energy=energy,
        brightness=brightness,
        bpm=bpm,
        flatness=mean_flatness,
        onset_reg=onset_reg,
        rms_std=rms_std,
    )

    return {
        "embedding": [round(float(x), 6) for x in vec],
        "mood": mood,
        "energy": round(energy, 4),
        "brightness": round(brightness, 4),
        "bpm": round(bpm, 2),
    }


def analyze_file(path: str, duration: float = 0.0) -> dict[str, Any]:
    samples = decode_audio(path, duration=duration)
    return analyze_samples(samples)


def run_worker() -> int:
    """Persistent worker loop reading newline-delimited JSON requests from stdin."""
    while True:
        raw_line = sys.stdin.readline()
        if not raw_line:
            break
        line = raw_line.strip()
        if not line:
            continue
        try:
            req = json.loads(line)
            if not isinstance(req, dict):
                raise ValueError("request must be a JSON object")
            path = str(req.get("path") or "")
            if not path:
                raise ValueError("missing required field 'path'")
            dur = float(req.get("duration", 0.0) or 0.0)
            res = analyze_file(path, duration=dur)
            resp: dict[str, Any] = {"ok": True, "result": res}
        except Exception as exc:
            resp = {"ok": False, "error": str(exc)}
        try:
            sys.stdout.write(json.dumps(resp) + "\n")
            sys.stdout.flush()
        except BrokenPipeError:
            return 0
    return 0


def main(argv: list[str]) -> int:
    if len(argv) >= 2 and argv[1] == "--worker":
        return run_worker()

    if len(argv) >= 2 and argv[1] == "--batch":
        raw = sys.stdin.read()
        items = json.loads(raw) if raw.strip() else []
        results = []
        for item in items:
            if isinstance(item, str):
                item_id, path, dur = item, item, 0.0
            else:
                item_id = str(item.get("id", item.get("path", "")))
                path = str(item["path"])
                dur = float(item.get("duration", 0.0) or 0.0)
            try:
                res = analyze_file(path, duration=dur)
                res["id"] = item_id
                results.append(res)
            except Exception as exc:
                results.append({"id": item_id, "error": str(exc)})
        json.dump(results, sys.stdout)
        sys.stdout.write("\n")
        return 0

    if len(argv) < 2:
        sys.stderr.write("usage: analyzer.py <audio_file_path> [duration_seconds]\n")
        return 2

    path = argv[1]
    duration = float(argv[2]) if len(argv) >= 3 else 0.0
    try:
        res = analyze_file(path, duration=duration)
    except Exception as exc:
        sys.stderr.write(f"error: {exc}\n")
        return 1

    json.dump(res, sys.stdout)
    sys.stdout.write("\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
