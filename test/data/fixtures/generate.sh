#!/bin/sh
# Regenerates the M1 fixture set deterministically.
#
# The committed fixtures under test/data/fixtures/ are the output of this
# script (m1-scanner.md §7). 11 audio formats; ape + dsf are minimal
# hand-crafted containers (ffmpeg has no encoders for them), the other 9
# are real ffmpeg encodes. Tags + cover are written by the fixgen tool.
#
# Usage (from the repo root):  sh test/data/fixtures/generate.sh
#
# Requires: ffmpeg, python3, go (for fixgen).

set -eu

cd "$(dirname "$0")/../../.."
FIX=test/data/fixtures
FF="${FFMPEG:-ffmpeg}"

rm -rf "$FIX/album1" "$FIX/album2" "$FIX/compilation" "$FIX/.hidden"
mkdir -p "$FIX/album1" "$FIX/album2" "$FIX/compilation"

# --- 1. cover.png: deterministic 64x64 PNG (no PIL dependency) ---
python3 - "$FIX/cover.png" <<'PY'
import struct, sys, zlib
w = h = 64
def chunk(t, d):
    return struct.pack('>I', len(d)) + t + d + struct.pack('>I', zlib.crc32(t + d) & 0xffffffff)
raw = b''.join(b'\x00' + bytes([0xE6, 0x3A, 0x3A]) * w for _ in range(h))
png = (b'\x89PNG\r\n\x1a\n'
       + chunk(b'IHDR', struct.pack('>IIBBBBB', w, h, 8, 2, 0, 0, 0))
       + chunk(b'IDAT', zlib.compress(raw))
       + chunk(b'IEND', b''))
open(sys.argv[1], 'wb').write(png)
PY

# --- 2. raw audio (9 formats via ffmpeg) ---
enc() { # enc <dest> <codec args...>
    "$FF" -hide_banner -loglevel error -y -f lavfi -i "sine=frequency=440:duration=2" -ac 2 "$@" "$1"
}
enc "$FIX/album1/track-a.flac" -c:a flac
enc "$FIX/album1/track-b.ogg"  -c:a libvorbis
enc "$FIX/album1/track-c.opus" -c:a libopus
enc "$FIX/album1/track-d.m4a"  -c:a aac
enc "$FIX/album1/track-e.aac"  -f adts -c:a aac
enc "$FIX/album1/track-f.wav"  -c:a pcm_s16le
enc "$FIX/album1/track-g.aiff" -c:a pcm_s16le
enc "$FIX/album1/track-k.mp3"  -c:a libmp3lame
enc "$FIX/album1/track-i.wv"   -c:a wavpack
enc "$FIX/album2/track-a.flac" -c:a flac
enc "$FIX/album2/track-b.ogg"  -c:a libvorbis
enc "$FIX/compilation/track-x.flac" -c:a flac
enc "$FIX/compilation/track-y.ogg"  -c:a libvorbis

# --- 3. ape + dsf skeletons (valid containers; TagLib reads the headers) ---
python3 - "$FIX/album1/track-h.ape" <<'PY'
# Minimal Monkey's Audio (APE 1.9.9, version 3995) container that TagLib
# 2.1.1's APE::Properties::analyzeCurrent() will parse for duration:
#   6B 'MAC '+u16 version=3995, 2B flags, 44B descriptor (first u32=52,
#   so no re-seek), then a 24B MAC header with the frame geometry fields.
# TagLib reads (from the 24B header): blocksPerFrame@4, finalFrameBlocks@8,
# totalFrames@12, bitsPerSample@16, channels@18, sampleRate@20 (all LE).
import struct, sys
blocks_per_frame = 2304
# 2.0 s @ 44100 Hz = 88200 samples = (39-1)*2304 + 1032
final_blocks = 1032
total_frames = 39
hdr = (b'MAC ' + struct.pack('<HH', 3995, 0)                    # 8B (0-7)
       + struct.pack('<I', 52) + b'\x00' * 40                   # descriptor 44B (8-51)
       + b'\x00' * 4
       + struct.pack('<I', blocks_per_frame)                    # @4
       + struct.pack('<I', final_blocks)                        # @8
       + struct.pack('<I', total_frames)                        # @12
       + struct.pack('<H', 16)                                  # bps @16
       + struct.pack('<H', 2)                                   # ch  @18
       + struct.pack('<I', 44100))                              # rate@20
open(sys.argv[1], 'wb').write(hdr + b'\x00' * 4096)
PY
python3 - "$FIX/album1/track-j.dsf" <<'PY'
# Minimal legacy DSDIFF (.dsf) container, the layout TagLib 2.1.1's
# DSF::File expects (see taglib v2.1.1 tests/data/empty10ms.dsf):
#   'DSD ' + u64(28, fixed) + u64(file size) + u64(metadata offset, 0)
#   'fmt ' + u64(52, fixed) + 10 x u32 (fmt payload)
#   'data' + u64(data size) + DSD bitstream (1 bit/sample/channel)
import struct, sys
sample_rate = 2822400
sample_count = 5644800      # 2.0 s mono
data_len = sample_count // 8  # 1 bit/sample
fmt = struct.pack('<10I', 1, 0, 1, 1, sample_rate, 1,
                  sample_count, 0, 4096, 0)
body = (b'DSD ' + struct.pack('<QQQ', 28, 0, 0)  # sizes patched below
        + b'fmt ' + struct.pack('<Q', 52) + fmt
        + b'data' + struct.pack('<Q', data_len) + bytes(data_len))
file_size = len(body)
body = body[:12] + struct.pack('<Q', file_size) + body[20:]
open(sys.argv[1], 'wb').write(body)
PY

# --- 4. non-audio / edge-case files (m1-scanner.md §7 synthetic library) ---
# .lrc sidecar beside a track: M1 stats it into the manifest ('lrc') but
# does not attach lyrics (that is M2). Folder art: manifest type 'art',
# cover chain v2 is M2. Hidden dir + junk: must not be scanned at all.
cp "$FIX/cover.png" "$FIX/album1/cover.jpg"
printf '[00:00.00] fixture sidecar lyrics\n[00:01.00] second line\n' > "$FIX/album1/track-a.flac.lrc"
printf 'fixture notes: non-audio junk, must land in the manifest as other\n' > "$FIX/album1/README.txt"
mkdir -p "$FIX/.hidden"
cp "$FIX/album2/track-a.flac" "$FIX/.hidden/junk.flac"
printf 'hidden dotfile, must not be scanned\n' > "$FIX/.hidden/.notes.txt"

# --- 5. tags + cover (fixgen) ---
go run ./test/tools/fixgen "$FIX"

echo "fixtures regenerated in $FIX"
