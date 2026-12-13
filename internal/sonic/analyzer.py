#!/usr/bin/env python3
"""Onzoku Sonic Analyzer.

Decodes a 60-second audio slice centered on the track via ffmpeg and extracts
a 64-dimensional L2-normalized acoustic embedding along with mood, energy,
brightness, and BPM estimates using only numpy and scipy.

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
from scipy.fft import rfft, rfftfreq
from scipy.signal import get_window

SAMPLE_RATE = 22050
SLICE_SECONDS = 60.0
FRAME_SIZE = 2048
HOP_SIZE = 512
N_MELS = 20
N_CHROMA = 12
EMBEDDING_DIMS = 64  # 40 (20 mel mean+std) + 12 (chroma) + 10 (spectral/rms/zcr) + 2 (bpm + onset_reg)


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


def decode_audio(path: str, duration: float = 0.0) -> np.ndarray:
    """Decode up to SLICE_SECONDS centered on the track into mono float32 PCM."""
    if duration <= 0:
        duration = probe_duration(path)

    start_sec = max(0.0, (duration - SLICE_SECONDS) / 2.0) if duration > SLICE_SECONDS else 0.0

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
        f"{SLICE_SECONDS:.1f}",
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

    # Sanitize any non-finite samples.
    if not np.all(np.isfinite(samples)):
        samples = np.nan_to_num(samples, nan=0.0, posinf=0.0, neginf=0.0)

    return samples


def hz_to_mel(hz: np.ndarray | float) -> np.ndarray | float:
    return 2595.0 * np.log10(1.0 + np.asarray(hz, dtype=np.float64) / 700.0)


def mel_to_hz(mel: np.ndarray | float) -> np.ndarray | float:
    return 700.0 * (10.0 ** (np.asarray(mel, dtype=np.float64) / 2595.0) - 1.0)


def build_mel_filterbank(sr: int, n_fft: int, n_mels: int, fmin: float = 30.0, fmax: float | None = None) -> np.ndarray:
    """Build a triangular mel filterbank of shape (n_mels, n_fft // 2 + 1)."""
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
    # Slaney-style area normalization
    enorm = 2.0 / np.maximum(hz_points[2 : n_mels + 2] - hz_points[:n_mels], 1e-9)
    fb *= enorm[:, np.newaxis]
    return fb


def build_chroma_filterbank(sr: int, n_fft: int, n_chroma: int = 12) -> np.ndarray:
    """Map FFT bins (50 Hz .. 5000 Hz) onto 12 pitch classes."""
    freqs = rfftfreq(n_fft, d=1.0 / sr)
    cb = np.zeros((n_chroma, freqs.size), dtype=np.float64)
    valid = (freqs >= 50.0) & (freqs <= 5000.0)
    midi = 69.0 + 12.0 * np.log2(np.maximum(freqs[valid], 1e-9) / 440.0)
    pitch_class = np.mod(np.round(midi).astype(int), n_chroma)
    valid_indices = np.nonzero(valid)[0]
    for idx, pc in zip(valid_indices, pitch_class):
        cb[pc, idx] = 1.0
    row_sums = cb.sum(axis=1, keepdims=True)
    cb = np.divide(cb, np.maximum(row_sums, 1.0))
    return cb


_MEL_FB = build_mel_filterbank(SAMPLE_RATE, FRAME_SIZE, N_MELS)
_CHROMA_FB = build_chroma_filterbank(SAMPLE_RATE, FRAME_SIZE, N_CHROMA)
_WINDOW = get_window("hann", FRAME_SIZE, fftbins=True).astype(np.float64)
_FREQS = rfftfreq(FRAME_SIZE, d=1.0 / SAMPLE_RATE)


def estimate_tempo_and_regularity(log_mel: np.ndarray) -> tuple[float, float]:
    """Estimate BPM (60..190) and onset regularity (0..1) via onset-envelope autocorrelation."""
    if log_mel.shape[0] < 8:
        return 100.0, 0.0

    # Spectral flux onset envelope
    diff = np.diff(log_mel, axis=0)
    onset = np.maximum(diff, 0.0).mean(axis=1)
    onset = onset - onset.mean()
    std = float(onset.std())
    if std < 1e-9:
        return 90.0, 0.0
    onset = onset / std

    n = onset.size
    ac = np.correlate(onset, onset, mode="full")[n - 1 :]
    if ac[0] <= 1e-9:
        return 90.0, 0.0
    ac = ac / ac[0]

    frames_per_sec = SAMPLE_RATE / HOP_SIZE
    min_bpm, max_bpm = 60.0, 190.0
    min_lag = max(1, int(round(frames_per_sec * 60.0 / max_bpm)))
    max_lag = min(ac.size - 1, int(round(frames_per_sec * 60.0 / min_bpm)))
    if max_lag <= min_lag:
        return 100.0, 0.0

    region = ac[min_lag : max_lag + 1]
    # Mild perceptual prior favoring ~115 BPM
    lags = np.arange(min_lag, max_lag + 1, dtype=np.float64)
    bpms = 60.0 * frames_per_sec / lags
    prior = np.exp(-0.5 * ((np.log2(bpms / 115.0)) / 0.85) ** 2)
    weighted = region * prior

    best_idx = int(np.argmax(weighted))
    best_lag = min_lag + best_idx
    bpm = float(60.0 * frames_per_sec / best_lag)
    regularity = float(np.clip(region[best_idx], 0.0, 1.0))
    return bpm, regularity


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
    """Compute the 64-dim embedding and scalar audio descriptors."""
    if samples.size < FRAME_SIZE:
        samples = np.pad(samples, (0, FRAME_SIZE - samples.size))

    # Frame the signal with stride tricks
    n_frames = 1 + (samples.size - FRAME_SIZE) // HOP_SIZE
    stride = samples.strides[0]
    frames = np.lib.stride_tricks.as_strided(
        samples,
        shape=(n_frames, FRAME_SIZE),
        strides=(HOP_SIZE * stride, stride),
    ).astype(np.float64, copy=False)

    # Time-domain features: RMS & ZCR
    rms = np.sqrt(np.mean(frames * frames, axis=1) + 1e-12)
    signs = np.signbit(frames)
    zcr = np.mean(signs[:, 1:] != signs[:, :-1], axis=1)

    # STFT power spectrum
    windowed = frames * _WINDOW[np.newaxis, :]
    spec = np.abs(rfft(windowed, axis=1))
    power = spec * spec
    mag_sum = np.sum(spec, axis=1) + 1e-12

    # 1) 20 log-mel bands (mean + std = 40 dims)
    mel_spec = power @ _MEL_FB.T
    log_mel = np.log1p(mel_spec)
    mel_mean = np.mean(log_mel, axis=0)
    mel_std = np.std(log_mel, axis=0)

    # Scale log-mel features to roughly unit variance range
    mel_mean_s = mel_mean / 5.0
    mel_std_s = mel_std / 2.5

    # 2) 12-bin chroma (12 dims)
    chroma = power @ _CHROMA_FB.T
    chroma_norm = chroma / (np.sum(chroma, axis=1, keepdims=True) + 1e-12)
    chroma_mean = np.mean(chroma_norm, axis=0)

    # 3) Spectral + ZCR + RMS features (10 dims)
    nyquist = SAMPLE_RATE / 2.0
    centroid = (spec @ _FREQS) / mag_sum
    centroid_norm = centroid / nyquist

    diff_sq = (_FREQS[np.newaxis, :] - centroid[:, np.newaxis]) ** 2
    bandwidth = np.sqrt(np.sum(spec * diff_sq, axis=1) / mag_sum + 1e-12)
    bandwidth_norm = bandwidth / nyquist

    cum_power = np.cumsum(power, axis=1)
    total_power = cum_power[:, -1:] + 1e-12
    rolloff_idx = np.argmax(cum_power >= 0.85 * total_power, axis=1)
    rolloff_norm = _FREQS[rolloff_idx] / nyquist

    geo_mean = np.exp(np.mean(np.log(power + 1e-12), axis=1))
    arith_mean = np.mean(power, axis=1) + 1e-12
    flatness = np.clip(geo_mean / arith_mean, 0.0, 1.0)

    spectral_vec = np.array(
        [
            float(np.mean(centroid_norm)),
            float(np.std(centroid_norm)),
            float(np.mean(bandwidth_norm)),
            float(np.std(bandwidth_norm)),
            float(np.mean(rolloff_norm)),
            float(np.mean(flatness)),
            float(np.mean(zcr)),
            float(np.std(zcr)),
            float(np.mean(rms)),
            float(np.std(rms)),
        ],
        dtype=np.float64,
    )

    # 4) Tempo / BPM + onset regularity (2 dims)
    bpm, onset_reg = estimate_tempo_and_regularity(log_mel)
    rhythm_vec = np.array(
        [
            float(np.clip(bpm / 200.0, 0.0, 1.0)),
            float(np.clip(onset_reg, 0.0, 1.0)),
        ],
        dtype=np.float64,
    )

    vec = np.concatenate([mel_mean_s, mel_std_s, chroma_mean, spectral_vec, rhythm_vec])
    assert vec.size == EMBEDDING_DIMS, f"expected {EMBEDDING_DIMS} dims, got {vec.size}"

    vec = np.nan_to_num(vec, nan=0.0, posinf=0.0, neginf=0.0)
    norm = float(np.linalg.norm(vec))
    if norm > 1e-12:
        vec = vec / norm

    # Summary descriptors
    rms_mean = float(np.mean(rms))
    rms_std = float(np.std(rms))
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
