"""Unit tests for Onzoku's Sonic audio analyzer (analyzer.py)."""

from __future__ import annotations

import importlib.util
import io
import json
import math
import os
import shutil
import struct
import sys
import tempfile
import unittest
import wave
from pathlib import Path
from unittest import mock

_SONIC_DIR = Path(__file__).resolve().parent
if str(_SONIC_DIR) not in sys.path:
    sys.path.insert(0, str(_SONIC_DIR))

_HAS_NUMPY = importlib.util.find_spec("numpy") is not None
_HAS_SCIPY = importlib.util.find_spec("scipy") is not None
_HAS_FFMPEG = shutil.which("ffmpeg") is not None

if _HAS_NUMPY and _HAS_SCIPY:
    import numpy as np
    import analyzer  # type: ignore[import-not-found]
else:  # pragma: no cover - graceful skip when deps absent
    np = None  # type: ignore[assignment]
    analyzer = None  # type: ignore[assignment]

CANONICAL_MOODS = frozenset({
    "ambient",
    "energetic",
    "intense",
    "upbeat",
    "dark",
    "acoustic",
    "melancholic",
    "chill",
})


def _write_pcm_wav(path: Path, samples_f64: list[float], sample_rate: int = 22050) -> None:
    """Write mono 16-bit PCM WAV from normalized [-1.0, 1.0] float samples."""
    pcm = bytearray()
    for s in samples_f64:
        clamped = max(-1.0, min(1.0, s))
        pcm.extend(struct.pack("<h", int(round(clamped * 32767.0))))
    with wave.open(str(path), "wb") as wf:
        wf.setnchannels(1)
        wf.setsampwidth(2)
        wf.setframerate(sample_rate)
        wf.writeframes(bytes(pcm))


def _sine_wave(freq_hz: float, duration_sec: float = 4.0, amp: float = 0.5, sr: int = 22050) -> list[float]:
    n = int(sr * duration_sec)
    two_pi_f = 2.0 * math.pi * freq_hz / sr
    return [amp * math.sin(two_pi_f * i) for i in range(n)]


def _harmonic_chord(freqs_hz: list[float], duration_sec: float = 4.0, amp: float = 0.25, sr: int = 22050) -> list[float]:
    n = int(sr * duration_sec)
    out = [0.0] * n
    for f in freqs_hz:
        w = 2.0 * math.pi * f / sr
        for i in range(n):
            out[i] += amp * math.sin(w * i)
    return out


def _percussive_pulse(bpm: float = 120.0, duration_sec: float = 6.0, sr: int = 22050) -> list[float]:
    """Generate periodic broadband click/burst pulses at the given BPM."""
    n = int(sr * duration_sec)
    out = [0.0] * n
    beat_samples = int(round(sr * 60.0 / bpm))
    burst_len = int(0.035 * sr)
    for start in range(0, n, beat_samples):
        for k in range(burst_len):
            idx = start + k
            if idx >= n:
                break
            env = math.exp(-k / (0.008 * sr))
            # Mix deterministic frequencies across low/mid/high to excite spectral flux
            tone = (
                0.5 * math.sin(2.0 * math.pi * 110.0 * k / sr)
                + 0.35 * math.sin(2.0 * math.pi * 1320.0 * k / sr)
                + 0.25 * math.sin(2.0 * math.pi * 4400.0 * k / sr)
            )
            out[idx] = max(-1.0, min(1.0, 0.85 * env * tone))
    return out


@unittest.skipUnless(_HAS_NUMPY and _HAS_SCIPY, "numpy and scipy are required for sonic analyzer tests")
class SonicAnalyzerTests(unittest.TestCase):
    def _assert_valid_result(self, res: dict) -> None:
        self.assertIn("embedding", res)
        emb = res["embedding"]
        self.assertIsInstance(emb, list)
        self.assertEqual(len(emb), 128)
        self.assertTrue(all(isinstance(x, (int, float)) and math.isfinite(x) for x in emb))

        norm = math.sqrt(sum(x * x for x in emb))
        self.assertAlmostEqual(norm, 1.0, places=3)

        self.assertIn(res["mood"], CANONICAL_MOODS)
        self.assertIsInstance(res["energy"], float)
        self.assertGreaterEqual(res["energy"], 0.0)
        self.assertLessEqual(res["energy"], 1.0)

        self.assertIsInstance(res["brightness"], float)
        self.assertGreaterEqual(res["brightness"], 0.0)
        self.assertLessEqual(res["brightness"], 1.0)

        self.assertIsInstance(res["bpm"], float)
        self.assertTrue(math.isfinite(res["bpm"]))
        self.assertGreater(res["bpm"], 0.0)

    def test_analyze_samples_synthetic_waveforms(self) -> None:
        sine = np.array(_sine_wave(440.0, duration_sec=4.0), dtype=np.float32)
        chord = np.array(_harmonic_chord([261.63, 329.63, 392.00, 783.99], duration_sec=4.0), dtype=np.float32)
        pulse = np.array(_percussive_pulse(bpm=120.0, duration_sec=6.0), dtype=np.float32)

        res_sine = analyzer.analyze_samples(sine)
        res_chord = analyzer.analyze_samples(chord)
        res_pulse = analyzer.analyze_samples(pulse)

        self._assert_valid_result(res_sine)
        self._assert_valid_result(res_chord)
        self._assert_valid_result(res_pulse)

        # Bright multi-octave chord should have higher brightness than pure 440Hz sine.
        self.assertGreater(res_chord["brightness"], res_sine["brightness"])

        # Cosine similarity between distinct acoustic textures should be < 0.99.
        cos_sine_pulse = sum(a * b for a, b in zip(res_sine["embedding"], res_pulse["embedding"]))
        self.assertLess(cos_sine_pulse, 0.99)

        # Percussive pulse at 120 BPM should land near 120 (or harmonic octave 60/120).
        self.assertGreaterEqual(res_pulse["bpm"], 55.0)
        self.assertLessEqual(res_pulse["bpm"], 200.0)

    def test_analyze_samples_short_and_silent_buffers(self) -> None:
        short = np.array(_sine_wave(220.0, duration_sec=0.02), dtype=np.float32)
        silent = np.zeros(22050 * 2, dtype=np.float32)

        res_short = analyzer.analyze_samples(short)
        res_silent = analyzer.analyze_samples(silent)

        self._assert_valid_result(res_short)
        # Silent signal has zero energy/brightness and finite embedding (may be zero vector).
        self.assertEqual(len(res_silent["embedding"]), 128)
        self.assertTrue(all(math.isfinite(x) for x in res_silent["embedding"]))
        self.assertEqual(res_silent["energy"], 0.0)
        self.assertIn(res_silent["mood"], CANONICAL_MOODS)

    @unittest.skipUnless(_HAS_FFMPEG, "ffmpeg is required for file decoding tests")
    def test_analyze_file_wav_fixtures_and_cli_modes(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            sine_wav = tmp_path / "sine_440.wav"
            chord_wav = tmp_path / "chord_c_maj.wav"
            pulse_wav = tmp_path / "pulse_120bpm.wav"
            corrupt_file = tmp_path / "corrupt.wav"

            _write_pcm_wav(sine_wav, _sine_wave(440.0, duration_sec=3.0))
            _write_pcm_wav(chord_wav, _harmonic_chord([261.63, 329.63, 392.0], duration_sec=3.0))
            _write_pcm_wav(pulse_wav, _percussive_pulse(bpm=120.0, duration_sec=5.0))
            corrupt_file.write_bytes(b"RIFF\x00\x00\x00\x00NOT_A_VALID_WAV_PAYLOAD")

            for wav_path in (sine_wav, chord_wav, pulse_wav):
                res = analyzer.analyze_file(str(wav_path))
                self._assert_valid_result(res)

            # Corrupt and missing files raise RuntimeError cleanly.
            with self.assertRaises(RuntimeError):
                analyzer.analyze_file(str(corrupt_file))
            missing = tmp_path / "does_not_exist.wav"
            with self.assertRaises(RuntimeError):
                analyzer.analyze_file(str(missing))

            # CLI single-file error exit code = 1
            stderr_buf = io.StringIO()
            with mock.patch.object(sys, "stderr", stderr_buf):
                rc = analyzer.main(["analyzer.py", str(missing)])
            self.assertEqual(rc, 1)

            # --worker mode handles valid + invalid requests without crashing
            worker_in = io.StringIO(
                json.dumps({"path": str(sine_wav), "duration": 3.0}) + "\n"
                + json.dumps({"path": str(missing), "duration": 1.0}) + "\n"
                + "{broken-json\n"
            )
            worker_out = io.StringIO()
            with mock.patch.object(sys, "stdin", worker_in), mock.patch.object(sys, "stdout", worker_out):
                rc = analyzer.run_worker()
            self.assertEqual(rc, 0)
            lines = [json.loads(line) for line in worker_out.getvalue().strip().splitlines()]
            self.assertEqual(len(lines), 3)
            self.assertTrue(lines[0]["ok"])
            self._assert_valid_result(lines[0]["result"])
            self.assertFalse(lines[1]["ok"])
            self.assertIn("error", lines[1])
            self.assertFalse(lines[2]["ok"])
            self.assertIn("error", lines[2])

    def test_error_handling_without_ffmpeg_dependency(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            missing = os.path.join(tmp, "missing.wav")
            proc_fail = mock.Mock(returncode=1, stdout=b"", stderr=b"No such file")
            with mock.patch.object(analyzer.subprocess, "run", return_value=proc_fail):
                with self.assertRaises(RuntimeError):
                    analyzer.analyze_file(missing, duration=1.0)


if __name__ == "__main__":
    unittest.main()
