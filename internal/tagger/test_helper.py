#!/usr/bin/env python3
"""Unit tests for Onzoku's beets tagging helper (helper.py)."""

from __future__ import annotations

import importlib.util
import os
import sys
import tempfile
import types
import unittest
from unittest import mock

_HELPER_PATH = os.path.join(os.path.dirname(os.path.abspath(__file__)), "helper.py")
_SPEC = importlib.util.spec_from_file_location("onzoku_tagger_helper", _HELPER_PATH)
assert _SPEC is not None and _SPEC.loader is not None
helper = importlib.util.module_from_spec(_SPEC)
_SPEC.loader.exec_module(helper)


class TestParseFilenameHints(unittest.TestCase):
    def test_artist_dash_title(self) -> None:
        hints = helper.parse_filename_hints("Tokyo Manaka - Poor Poor.flac")
        self.assertGreaterEqual(len(hints), 2)
        self.assertEqual(hints[0]["artist"], "Tokyo Manaka")
        self.assertEqual(hints[0]["title"], "Poor Poor")
        # Secondary swapped hint
        self.assertEqual(hints[1]["artist"], "Poor Poor")
        self.assertEqual(hints[1]["title"], "Tokyo Manaka")

    def test_cjk_wav_artist_dash_title(self) -> None:
        hints = helper.parse_filename_hints("なきそ - い咒り.wav")
        self.assertGreaterEqual(len(hints), 1)
        self.assertEqual(hints[0]["artist"], "なきそ")
        self.assertEqual(hints[0]["title"], "い咒り")

    def test_ytdlp_big_solidus_with_feat(self) -> None:
        hints = helper.parse_filename_hints("虚無さん ⧸ ¿？ feat.flower.flac")
        self.assertEqual(len(hints), 2)
        # Primary: Title ⧸ Artist (cleaned of feat.)
        self.assertEqual(hints[0]["title"], "虚無さん")
        self.assertEqual(hints[0]["artist"], "¿？")
        self.assertEqual(hints[0].get("raw_artist"), "¿？ feat.flower")
        # Secondary swapped: Artist ⧸ Title
        self.assertEqual(hints[1]["artist"], "虚無さん")
        self.assertEqual(hints[1]["title"], "¿？")

    def test_fullwidth_slash_and_pipe(self) -> None:
        h_slash = helper.parse_filename_hints("夜に駆ける ／ YOASOBI.flac")
        self.assertEqual(h_slash[0]["title"], "夜に駆ける")
        self.assertEqual(h_slash[0]["artist"], "YOASOBI")

        h_pipe = helper.parse_filename_hints("Idol ｜ YOASOBI [Official Video].opus")
        self.assertEqual(h_pipe[0]["title"], "Idol")
        self.assertEqual(h_pipe[0]["artist"], "YOASOBI")

    def test_leading_track_number_and_noise_suffix(self) -> None:
        hints = helper.parse_filename_hints("01 - Artist - Track (Official Video).mp3")
        self.assertGreaterEqual(len(hints), 1)
        self.assertEqual(hints[0]["artist"], "Artist")
        self.assertEqual(hints[0]["title"], "Track")

        hints2 = helper.parse_filename_hints("1-02. Daft Punk - Digital Love [FLAC] [dQw4w9WgXcQ].flac")
        self.assertEqual(hints2[0]["artist"], "Daft Punk")
        self.assertEqual(hints2[0]["title"], "Digital Love")


class TestScoringAndSimilarity(unittest.TestCase):
    def test_acoustid_honest_confidence(self) -> None:
        # 99.1% match (Tokyo Manaka - Poor Poor -> 東京真中, 重音テト - プアプア)
        c1 = helper.score_acoustid_confidence(0.991, actual_dur=162.0, matched_dur=162.5)
        self.assertGreaterEqual(c1, 98.0)
        self.assertLessEqual(c1, 99.5)

        # 99.996% match (なきそ - い咒り.wav with blank tags)
        c2 = helper.score_acoustid_confidence(0.99996, actual_dur=140.0, matched_dur=140.0)
        self.assertGreaterEqual(c2, 99.0)
        self.assertLessEqual(c2, 99.5)

        # 0.95 match with <= 5s duration diff -> ~92-95%
        c3 = helper.score_acoustid_confidence(0.95, actual_dur=180.0, matched_dur=184.0)
        self.assertGreaterEqual(c3, 92.0)
        self.assertLessEqual(c3, 96.0)

        # Severe duration mismatch drops confidence sharply
        c_bad_dur = helper.score_acoustid_confidence(0.95, actual_dur=180.0, matched_dur=240.0)
        self.assertLess(c_bad_dur, 65.0)

    def test_nfkc_artist_similarity_and_metadata_confidence(self) -> None:
        # "¿？" (with fullwidth question mark) matches "¿?shimon" via NFKC + prefix matching
        sim = helper._artist_similarity("¿？", ["¿?shimon"], raw_query_artist="¿？ feat.flower")
        self.assertGreaterEqual(sim, 0.78)

        conf = helper.score_metadata_confidence(
            query_title="虚無さん",
            query_artist="¿？",
            cand_title="虚無さん",
            cand_artists=["¿?shimon", "flower"],
            actual_dur=195.0,
            cand_dur=196.0,
            is_compilation=False,
            is_various_artists=False,
            mb_search_score=100,
            raw_query_artist="¿？ feat.flower",
        )
        self.assertGreaterEqual(conf, 90.0)

        # Same title/artist but 45s duration mismatch should be heavily penalized
        conf_wrong_dur = helper.score_metadata_confidence(
            query_title="虚無さん",
            query_artist="¿？",
            cand_title="虚無さん",
            cand_artists=["¿?shimon"],
            actual_dur=195.0,
            cand_dur=250.0,
        )
        self.assertLess(conf_wrong_dur, conf - 25.0)

        # Random Various Artists compilation penalized relative to official Single
        conf_va = helper.score_metadata_confidence(
            query_title="虚無さん",
            query_artist="¿？",
            cand_title="虚無さん",
            cand_artists=["¿?shimon"],
            actual_dur=195.0,
            cand_dur=195.0,
            is_compilation=True,
            is_various_artists=True,
        )
        self.assertLess(conf_va, conf - 12.0)


class TestReleaseSelectionAndFiltering(unittest.TestCase):
    def test_select_best_release_prefers_official_single_over_compilation(self) -> None:
        releases = [
            {
                "id": "11111111-1111-1111-1111-111111111111",
                "title": "Nit D'Hivern 2",
                "status": "Official",
                "date": "2024-01-01",
                "artist-credit": [{"name": "Various Artists"}],
                "release-group": {"primary-type": "Album", "secondary-types": ["Compilation"]},
                "track-count": 40,
            },
            {
                "id": "22222222-2222-2222-2222-222222222222",
                "title": "虚無さん (Bootleg)",
                "status": "Bootleg",
                "date": "2025-05-01",
                "artist-credit": [{"name": "¿?shimon"}],
                "release-group": {"primary-type": "Single", "secondary-types": []},
                "track-count": 1,
            },
            {
                "id": "37d286c4-f471-4132-9b1f-ce8681b703b3",
                "title": "虚無さん",
                "status": "Official",
                "date": "2025-05-08",
                "artist-credit": [{"name": "¿?shimon"}],
                "release-group": {"primary-type": "Single", "secondary-types": []},
                "track-count": 1,
            },
            {
                "id": "44444444-4444-4444-4444-444444444444",
                "title": "虚無さん (Reissue)",
                "status": "Official",
                "date": "2026-01-10",
                "artist-credit": [{"name": "¿?shimon"}],
                "release-group": {"primary-type": "Single", "secondary-types": []},
                "track-count": 1,
            },
        ]
        best = helper.select_best_release(releases, target_duration_sec=195.0)
        self.assertIsNotNone(best)
        assert best is not None
        self.assertEqual(best["id"], "37d286c4-f471-4132-9b1f-ce8681b703b3")

    def test_filter_candidates_drops_garbage_and_deduplicates(self) -> None:
        cands = [
            {"id": "rel-good", "confidence": 96.0, "tracks": [{"after": {"mbReleaseId": "rel-good", "mbRecordingId": "rec-1"}}]},
            {"id": "rel-good", "confidence": 82.0, "tracks": [{"after": {"mbReleaseId": "rel-good", "mbRecordingId": "rec-1"}}]},
            {"id": "rel-ok", "confidence": 55.0, "tracks": [{"after": {"mbReleaseId": "rel-ok", "mbRecordingId": "rec-2"}}]},
            {"id": "rel-weak", "confidence": 18.0, "tracks": [{"after": {"mbReleaseId": "rel-weak", "mbRecordingId": "rec-3"}}]},
            {"id": "rel-junk", "confidence": 9.5, "tracks": [{"after": {"mbReleaseId": "rel-junk", "mbRecordingId": "rec-4"}}]},
        ]
        kept = helper.filter_candidates(cands)
        self.assertEqual([c["id"] for c in kept], ["rel-good", "rel-ok"])
        self.assertEqual(kept[0]["confidence"], 96.0)

        # Outright floor (< 15%) drops even when there are no strong candidates
        only_junk = [{"id": "junk", "confidence": 12.0, "tracks": []}]
        self.assertEqual(helper.filter_candidates(only_junk), [])


class TestAcoustIDChromaAndEnrichment(unittest.TestCase):
    def test_populate_chroma_cache_and_resolve_acoustid_singleton(self) -> None:
        chroma_mod = types.ModuleType("beetsplug.chroma")
        chroma_mod._matches = {}
        chroma_mod._fingerprints = {}
        chroma_mod._acoustids = {}
        beetsplug_pkg = types.ModuleType("beetsplug")
        beetsplug_pkg.chroma = chroma_mod

        rec_id = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
        rel_id = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
        lookup_result = {
            "duration": 140.0,
            "fingerprint": "AQAAfakefp",
            "results": [
                {
                    "id": "acoustid-1",
                    "score": 0.99996,
                    "recordings": [
                        {
                            "id": rec_id,
                            "title": "い咒り",
                            "duration": 140,
                            "artists": [{"name": "なきそ"}],
                            "releasegroups": [
                                {
                                    "title": "い咒り",
                                    "type": "Single",
                                    "secondarytypes": [],
                                    "artists": [{"name": "なきそ"}],
                                    "releases": [
                                        {
                                            "id": rel_id,
                                            "title": "い咒り",
                                            "country": "JP",
                                            "date": {"year": 2024, "month": 8, "day": 2},
                                            "medium_count": 1,
                                            "track_count": 1,
                                            "mediums": [
                                                {
                                                    "position": 1,
                                                    "format": "Digital Media",
                                                    "track_count": 1,
                                                    "tracks": [{"position": 1, "title": "い咒り"}],
                                                }
                                            ],
                                        }
                                    ],
                                }
                            ],
                        }
                    ],
                }
            ],
        }

        fake_item = types.SimpleNamespace(path=b"/uploads/nakiso.wav")
        with mock.patch.dict(sys.modules, {"beetsplug": beetsplug_pkg, "beetsplug.chroma": chroma_mod}):
            helper._populate_chroma_cache(fake_item, lookup_result)

        self.assertEqual(chroma_mod._matches[b"/uploads/nakiso.wav"], ([rec_id], [rel_id]))
        self.assertEqual(chroma_mod._fingerprints[b"/uploads/nakiso.wav"], "AQAAfakefp")
        self.assertEqual(chroma_mod._acoustids[b"/uploads/nakiso.wav"], "acoustid-1")

        # Resolve singleton with completely blank .wav tags and mocked MB release enrichment
        before = {
            "path": "/uploads/なきそ - い咒り.wav",
            "filename": "なきそ - い咒り.wav",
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
            "duration": 140,
            "format": "wav",
        }
        mb_release = {
            "id": rel_id,
            "title": "い咒り",
            "status": "Official",
            "country": "JP",
            "date": "2024-08-02",
            "artist-credit": [{"artist": {"name": "なきそ"}}],
            "label-info": [{"label": {"name": "Self-Released"}}],
            "media": [
                {
                    "position": 1,
                    "format": "Digital Media",
                    "track-count": 1,
                    "tracks": [
                        {
                            "position": 1,
                            "title": "い咒り",
                            "length": 140000,
                            "recording": {"id": rec_id, "title": "い咒り", "length": 140000},
                        }
                    ],
                }
            ],
        }
        with mock.patch.object(helper, "_fetch_mb_release", return_value=mb_release):
            cands = helper._resolve_acoustid_singleton_candidates(
                before=before,
                lookup_result=lookup_result,
                singleton_template="$artist/$title",
                release_cache={},
            )

        self.assertEqual(len(cands), 1)
        cand = cands[0]
        self.assertGreaterEqual(cand["confidence"], 99.0)
        self.assertEqual(cand["album"], "い咒り")
        self.assertEqual(cand["artist"], "なきそ")
        self.assertEqual(cand["year"], 2024)
        self.assertEqual(cand["label"], "Self-Released")
        self.assertEqual(cand["coverUrl"], f"https://coverartarchive.org/release/{rel_id}/front-250")
        after = cand["tracks"][0]["after"]
        self.assertEqual(after["mbRecordingId"], rec_id)
        self.assertEqual(after["mbReleaseId"], rel_id)
        self.assertEqual(after["track"], 1)
        self.assertEqual(after["trackTotal"], 1)

    def test_metadata_singleton_does_not_mutate_before_and_enriches_release(self) -> None:
        rel_id = "37d286c4-f471-4132-9b1f-ce8681b703b3"
        rec_id = "cccccccc-cccc-cccc-cccc-cccccccccccc"
        before = {
            "path": "/uploads/虚無さん ⧸ ¿？ feat.flower.flac",
            "filename": "虚無さん ⧸ ¿？ feat.flower.flac",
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
            "duration": 195,
            "format": "flac",
        }
        fake_item = types.SimpleNamespace(path=b"/uploads/kyomu.flac", title="", artist="")
        mb_recs = [
            {
                "id": rec_id,
                "score": 100,
                "title": "虚無さん",
                "length": 195000,
                "artist-credit": [
                    {"artist": {"name": "¿?shimon"}},
                    {"artist": {"name": "flower"}},
                ],
                "releases": [
                    {
                        "id": rel_id,
                        "title": "虚無さん",
                        "status": "Official",
                        "date": "2025-05-08",
                        "artist-credit": [{"artist": {"name": "¿?shimon"}}],
                        "release-group": {"primary-type": "Single", "secondary-types": []},
                        "track-count": 1,
                    }
                ],
            }
        ]
        full_rel = {
            "id": rel_id,
            "title": "虚無さん",
            "status": "Official",
            "country": "XW",
            "date": "2025-05-08",
            "artist-credit": [{"artist": {"name": "¿?shimon"}}],
            "media": [
                {
                    "position": 1,
                    "format": "Digital Media",
                    "track-count": 1,
                    "tracks": [
                        {
                            "position": 1,
                            "title": "虚無さん",
                            "length": 195000,
                            "recording": {"id": rec_id, "title": "虚無さん", "length": 195000},
                        }
                    ],
                }
            ],
        }

        seen_item_fields: list[tuple[str, str]] = []

        def fake_tag_item(item: object) -> tuple[list[object], object]:
            seen_item_fields.append((getattr(item, "title", ""), getattr(item, "artist", "")))
            return ([], None)

        with (
            mock.patch.object(helper, "_search_mb_recordings", return_value=mb_recs),
            mock.patch.object(helper, "_fetch_mb_release", return_value=full_rel),
        ):
            cands = helper._identify_singleton_from_metadata(
                before=before,
                item=fake_item,
                tag_item_fn=fake_tag_item,
                singleton_template="$artist/$title",
                release_cache={},
            )

        # before must remain untouched (blank tags), and fake_item restored after tag_item
        self.assertEqual(before["title"], "")
        self.assertEqual(before["artist"], "")
        self.assertEqual(fake_item.title, "")
        self.assertEqual(fake_item.artist, "")
        self.assertEqual(seen_item_fields, [("虚無さん", "¿？")])

        self.assertGreaterEqual(len(cands), 1)
        top = cands[0]
        self.assertEqual(top["album"], "虚無さん")
        self.assertEqual(top["year"], 2025)
        self.assertEqual(top["coverUrl"], f"https://coverartarchive.org/release/{rel_id}/front-250")
        self.assertGreaterEqual(top["confidence"], 90.0)

    def test_album_per_track_distance_and_incomplete_mapping_penalty(self) -> None:
        with tempfile.TemporaryDirectory() as tmpdir:
            p1 = os.path.join(tmpdir, "01.flac")
            p2 = os.path.join(tmpdir, "02.flac")
            for p in (p1, p2):
                with open(p, "wb") as f:
                    f.write(b"fake")

            class _Obj:
                def __init__(self, **kw: object) -> None:
                    for k, v in kw.items():
                        setattr(self, k, v)

            item1 = _Obj(path=p1.encode("utf-8"))
            item2 = _Obj(path=p2.encode("utf-8"))

            t1_info = _Obj(
                title="Track One", artist="Band", artists=["Band"], index=1, length=200.0, track_id="r1"
            )
            t2_info = _Obj(
                title="Completely Different", artist="Other", artists=["Other"], index=2, length=350.0, track_id="r2"
            )
            alb_info = _Obj(
                album="My Album",
                artist="Band",
                artists=["Band"],
                album_id="12345678-1234-1234-1234-1234567890ab",
                year=2023,
                tracks=[t1_info, t2_info],
                data_source="MusicBrainz",
            )

            class FakeDist:
                def __init__(self, d: float, tracks: dict[object, float]):
                    self.distance = d
                    self.tracks = tracks

            full_match = _Obj(
                distance=FakeDist(0.10, {t1_info: 0.02, t2_info: 0.45}),
                info=alb_info,
                mapping={item1: t1_info, item2: t2_info},
            )
            partial_match = _Obj(
                distance=FakeDist(0.10, {t1_info: 0.02}),
                info=_Obj(
                    album="Partial Album",
                    artist="Band",
                    artists=["Band"],
                    album_id="22345678-1234-1234-1234-1234567890ab",
                    year=2023,
                    tracks=[t1_info],
                    data_source="MusicBrainz",
                ),
                mapping={item1: t1_info},  # Missing item2!
            )

            chroma_called_before_tag_album: list[bool] = []
            chroma_mod = types.ModuleType("beetsplug.chroma")
            chroma_mod._matches = {}
            chroma_mod._fingerprints = {}
            chroma_mod._acoustids = {}
            beetsplug_pkg = types.ModuleType("beetsplug")
            beetsplug_pkg.chroma = chroma_mod

            def fake_tag_album(_arg: object) -> tuple[str, str, list[object], object]:
                chroma_called_before_tag_album.append(bool(chroma_mod._matches))
                return ("Band", "My Album", [full_match, partial_match], None)

            beets_mod = types.ModuleType("beets")
            beets_autotag = types.ModuleType("beets.autotag")
            beets_autotag.tag_album = fake_tag_album
            beets_autotag.tag_item = lambda _x: ([], None)
            beets_library = types.ModuleType("beets.library")
            beets_library.Item = types.SimpleNamespace(
                from_path=lambda p: item1 if p == p1 else item2
            )
            beets_mod.autotag = beets_autotag
            beets_mod.library = beets_library

            fake_lookup = {
                "duration": 200.0,
                "fingerprint": "fp",
                "results": [
                    {
                        "id": "aid-1",
                        "score": 0.98,
                        "recordings": [{"id": "r1", "releasegroups": [{"releases": [{"id": alb_info.album_id}]}]}],
                    }
                ],
            }

            with (
                mock.patch.dict(
                    sys.modules,
                    {
                        "beets": beets_mod,
                        "beets.autotag": beets_autotag,
                        "beets.library": beets_library,
                        "beetsplug": beetsplug_pkg,
                        "beetsplug.chroma": chroma_mod,
                    },
                ),
                mock.patch.object(helper, "_configure_beets"),
                mock.patch.object(helper, "read_mediafile_tags", side_effect=lambda p: {
                    "path": p,
                    "filename": os.path.basename(p),
                    "title": "Track One" if p == p1 else "Track Two",
                    "artist": "Band",
                    "artists": ["Band"],
                    "album": "My Album",
                    "albumArtist": "Band",
                    "albumArtists": ["Band"],
                    "genre": "",
                    "year": 2023,
                    "track": 1 if p == p1 else 2,
                    "trackTotal": 2,
                    "disc": 1,
                    "discTotal": 1,
                    "duration": 200,
                    "format": "flac",
                }),
                mock.patch.object(helper.shutil, "which", return_value="/usr/bin/fpcalc"),
                mock.patch.object(helper, "_acoustid_lookup_file", return_value=fake_lookup),
            ):
                out = helper.cmd_identify({"files": [p1, p2], "useAcoustID": True})

            self.assertEqual(chroma_called_before_tag_album, [True])
            cands = out["candidates"]
            self.assertEqual(len(cands), 2)
            # Full match ranks higher than partial match (which is penalized for missing item2)
            self.assertEqual(cands[0]["album"], "My Album")
            self.assertEqual(cands[1]["album"], "Partial Album")
            self.assertGreater(cands[0]["confidence"], cands[1]["confidence"] + 15.0)
            # Per-track distances are distinct (0.02 vs 0.45), not identical album distance!
            t_dists = [t["distance"] for t in cands[0]["tracks"]]
            self.assertEqual(t_dists, [0.02, 0.45])


class TestExtractMBIDAndInteractiveSearch(unittest.TestCase):
    def test_extract_mbid_variants(self) -> None:
        uid = "37d286c4-f471-4132-9b1f-ce8681b703b3"
        rec_uid = "a6b8cb22-1111-2222-3333-444444444444"

        self.assertEqual(helper.extract_mbid(uid), ("", uid))
        self.assertEqual(helper.extract_mbid(f"  {uid.upper()}  "), ("", uid))
        self.assertEqual(
            helper.extract_mbid(f"https://musicbrainz.org/release/{uid}"),
            ("release", uid),
        )
        self.assertEqual(
            helper.extract_mbid(f"https://musicbrainz.org/release/{uid}/cover-art?foo=bar"),
            ("release", uid),
        )
        self.assertEqual(
            helper.extract_mbid(f"https://musicbrainz.org/recording/{rec_uid}"),
            ("recording", rec_uid),
        )
        self.assertEqual(
            helper.extract_mbid(f"http://beta.musicbrainz.org/recording/{rec_uid}/#top"),
            ("recording", rec_uid),
        )
        # Invalid or non-release/recording URLs return ("", "")
        self.assertEqual(helper.extract_mbid(""), ("", ""))
        self.assertEqual(helper.extract_mbid("not-a-uuid"), ("", ""))
        self.assertEqual(
            helper.extract_mbid(f"https://musicbrainz.org/artist/{uid}"),
            ("", ""),
        )

    def test_cmd_search_direct_release_id_singleton_and_multitrack(self) -> None:
        rel_id = "37d286c4-f471-4132-9b1f-ce8681b703b3"
        rec1 = "11111111-1111-1111-1111-111111111111"
        rec2 = "22222222-2222-2222-2222-222222222222"
        rec3 = "33333333-3333-3333-3333-333333333333"
        mb_release = {
            "id": rel_id,
            "title": "Discovery",
            "status": "Official",
            "country": "FR",
            "date": "2001-03-12",
            "artist-credit": [{"artist": {"name": "Daft Punk"}}],
            "label-info": [{"label": {"name": "Virgin"}}],
            "media": [
                {
                    "position": 1,
                    "format": "CD",
                    "track-count": 3,
                    "tracks": [
                        {
                            "position": 1,
                            "title": "One More Time",
                            "length": 320000,
                            "recording": {"id": rec1, "title": "One More Time", "length": 320000},
                        },
                        {
                            "position": 2,
                            "title": "Aerodynamic",
                            "length": 212000,
                            "recording": {"id": rec2, "title": "Aerodynamic", "length": 212000},
                        },
                        {
                            "position": 3,
                            "title": "Digital Love",
                            "length": 298000,
                            "recording": {"id": rec3, "title": "Digital Love", "length": 298000},
                        },
                    ],
                }
            ],
        }

        calls: list[tuple[str, dict[str, object] | None]] = []

        def fake_mb(endpoint: str, params: dict[str, object] | None = None) -> dict[str, object] | None:
            calls.append((endpoint, params))
            if endpoint == f"release/{rel_id}":
                return mb_release
            return None

        # 1. Singleton matched to track 3 ("Digital Love") by title/duration
        with mock.patch.object(helper, "_mb_get_json", side_effect=fake_mb):
            out_single = helper.cmd_search(
                {
                    "files": ["/music/digital_love.flac"],
                    "currentTags": [
                        {
                            "path": "/music/digital_love.flac",
                            "filename": "digital_love.flac",
                            "title": "Digital Love",
                            "artist": "Daft Punk",
                            "duration": 298,
                        }
                    ],
                    # Pass release URL into recordingId to verify seamless URL detection!
                    "recordingId": f"https://musicbrainz.org/release/{rel_id}",
                }
            )

        self.assertEqual(len(calls), 1)
        self.assertEqual(calls[0][0], f"release/{rel_id}")
        self.assertEqual(len(out_single["candidates"]), 1)
        sc = out_single["candidates"][0]
        self.assertEqual(sc["id"], rel_id)
        self.assertEqual(sc["dataSource"], "MusicBrainz (ID)")
        self.assertEqual(sc["album"], "Discovery")
        self.assertEqual(sc["artist"], "Daft Punk")
        self.assertEqual(sc["year"], 2001)
        self.assertEqual(sc["country"], "FR")
        self.assertEqual(sc["media"], "CD")
        self.assertEqual(sc["label"], "Virgin")
        self.assertEqual(sc["trackCount"], 3)
        self.assertEqual(sc["coverUrl"], f"https://coverartarchive.org/release/{rel_id}/front-250")
        self.assertEqual(len(sc["tracks"]), 1)
        self.assertEqual(sc["tracks"][0]["after"]["title"], "Digital Love")
        self.assertEqual(sc["tracks"][0]["after"]["track"], 3)
        self.assertEqual(sc["tracks"][0]["after"]["mbRecordingId"], rec3)
        self.assertEqual(sc["tracks"][0]["after"]["mbReleaseId"], rel_id)
        self.assertGreaterEqual(sc["confidence"], 90.0)

        # 2. Singleton with completely blank tags falls back to track 1
        with mock.patch.object(helper, "_mb_get_json", side_effect=fake_mb):
            out_blank = helper.cmd_search(
                {
                    "files": ["/music/unknown.flac"],
                    "currentTags": [
                        {
                            "path": "/music/unknown.flac",
                            "filename": "unknown.flac",
                            "title": "",
                            "artist": "",
                            "duration": 0,
                        }
                    ],
                    "releaseId": rel_id,
                }
            )
        self.assertEqual(out_blank["candidates"][0]["tracks"][0]["after"]["track"], 1)
        self.assertEqual(out_blank["candidates"][0]["tracks"][0]["after"]["title"], "One More Time")

        # 3. Multi-track shuffled album mapped greedily without duplicate tracks
        with mock.patch.object(helper, "_mb_get_json", side_effect=fake_mb):
            out_multi = helper.cmd_search(
                {
                    "files": ["/alb/c.flac", "/alb/a.flac", "/alb/b.flac"],
                    "currentTags": [
                        {"path": "/alb/c.flac", "filename": "c.flac", "title": "Digital Love", "duration": 299},
                        {"path": "/alb/a.flac", "filename": "a.flac", "title": "One More Time", "duration": 320},
                        {"path": "/alb/b.flac", "filename": "b.flac", "title": "Aerodynamic", "duration": 212},
                    ],
                    "query": f"https://musicbrainz.org/release/{rel_id}",
                }
            )
        self.assertEqual(len(out_multi["candidates"]), 1)
        mc = out_multi["candidates"][0]
        self.assertEqual(len(mc["tracks"]), 3)
        # Sorted by disc/track 1, 2, 3 and matched to a.flac, b.flac, c.flac respectively
        self.assertEqual(
            [(t["sourcePath"], t["after"]["track"], t["after"]["title"]) for t in mc["tracks"]],
            [
                ("/alb/a.flac", 1, "One More Time"),
                ("/alb/b.flac", 2, "Aerodynamic"),
                ("/alb/c.flac", 3, "Digital Love"),
            ],
        )
        # No duplicate recording IDs
        self.assertEqual(len({t["after"]["mbRecordingId"] for t in mc["tracks"]}), 3)
        self.assertTrue(mc["tracks"][0]["destPath"].startswith("Daft Punk/Discovery (2001)/01 - One More Time"))

    def test_cmd_search_direct_recording_id_expands_and_handles_zero_releases(self) -> None:
        rec_id = "a6b8cb22-1111-2222-3333-444444444444"
        rel_comp = "11111111-aaaa-bbbb-cccc-111111111111"
        rel_official = "22222222-aaaa-bbbb-cccc-222222222222"
        rel_reissue = "33333333-aaaa-bbbb-cccc-333333333333"

        mb_recording = {
            "id": rec_id,
            "title": "虚無さん",
            "length": 195000,
            "artist-credit": [{"artist": {"name": "¿?shimon"}}],
            "releases": [
                {
                    "id": rel_comp,
                    "title": "Vocaloid Mega Comp",
                    "status": "Official",
                    "date": "2026-01-01",
                    "artist-credit": [{"artist": {"name": "Various Artists"}}],
                    "release-group": {"primary-type": "Album", "secondary-types": ["Compilation"]},
                    "track-count": 40,
                },
                {
                    "id": rel_reissue,
                    "title": "虚無さん (Reissue)",
                    "status": "Official",
                    "date": "2026-02-01",
                    "artist-credit": [{"artist": {"name": "¿?shimon"}}],
                    "release-group": {"primary-type": "Single", "secondary-types": []},
                    "cover-art-archive": {"artwork": False, "front": False},
                    "track-count": 1,
                },
                {
                    "id": rel_official,
                    "title": "虚無さん",
                    "status": "Official",
                    "date": "2025-05-08",
                    "country": "XW",
                    "artist-credit": [{"artist": {"name": "¿?shimon"}}],
                    "release-group": {"primary-type": "Single", "secondary-types": []},
                    "cover-art-archive": {"artwork": True, "front": True},
                    "media": [
                        {
                            "position": 1,
                            "format": "Digital Media",
                            "track-count": 1,
                            "tracks": [
                                {
                                    "position": 1,
                                    "title": "虚無さん",
                                    "length": 195000,
                                    "recording": {"id": rec_id, "title": "虚無さん"},
                                }
                            ],
                        }
                    ],
                },
            ],
        }

        with mock.patch.object(helper, "_mb_get_json", return_value=mb_recording):
            out = helper.cmd_search(
                {
                    "files": ["/uploads/kyomu.flac"],
                    "currentTags": [{"path": "/uploads/kyomu.flac", "filename": "kyomu.flac", "duration": 195}],
                    # Pass recording URL into releaseId to verify cross-detection
                    "releaseId": f"https://musicbrainz.org/recording/{rec_id}",
                    "limit": 10,
                }
            )

        cands = out["candidates"]
        self.assertEqual(len(cands), 3)
        # Official earliest Single with cover art ranks first, compilation last
        self.assertEqual(cands[0]["id"], rel_official)
        self.assertEqual(cands[0]["dataSource"], "MusicBrainz (ID)")
        self.assertEqual(cands[0]["tracks"][0]["after"]["mbRecordingId"], rec_id)
        self.assertEqual(cands[-1]["id"], rel_comp)

        # Recording with zero releases still returns 1 recording-only candidate
        rec_no_rel = {
            "id": rec_id,
            "title": "Unreleased Demo",
            "length": 180000,
            "artist-credit": [{"artist": {"name": "Indie Artist"}}],
            "releases": [],
        }
        with mock.patch.object(helper, "_mb_get_json", return_value=rec_no_rel):
            out_empty = helper.cmd_search(
                {
                    "files": ["/uploads/demo.flac"],
                    "currentTags": [{"path": "/uploads/demo.flac", "filename": "demo.flac", "duration": 180}],
                    "recordingId": rec_id,
                }
            )
        self.assertEqual(len(out_empty["candidates"]), 1)
        rc = out_empty["candidates"][0]
        self.assertEqual(rc["id"], rec_id)
        self.assertEqual(rc["artist"], "Indie Artist")
        self.assertEqual(rc["tracks"][0]["after"]["title"], "Unreleased Demo")
        self.assertEqual(rc["tracks"][0]["after"]["mbRecordingId"], rec_id)

    def test_cmd_search_custom_recording_and_release_queries(self) -> None:
        rel1 = "44444444-4444-4444-4444-444444444444"
        rec1 = "55555555-5555-5555-5555-555555555555"
        calls: list[tuple[str, dict[str, object] | None]] = []

        def fake_mb(endpoint: str, params: dict[str, object] | None = None) -> dict[str, object] | None:
            calls.append((endpoint, params))
            if endpoint == "recording":
                return {
                    "recordings": [
                        {
                            "id": rec1,
                            "score": 100,
                            "title": "One More Time",
                            "length": 320000,
                            "artist-credit": [{"artist": {"name": "Daft Punk"}}],
                            "releases": [
                                {
                                    "id": rel1,
                                    "title": "Discovery",
                                    "status": "Official",
                                    "date": "2001-03-12",
                                    "country": "FR",
                                    "artist-credit": [{"artist": {"name": "Daft Punk"}}],
                                    "release-group": {"primary-type": "Album", "secondary-types": []},
                                    "track-count": 14,
                                }
                            ],
                        }
                    ]
                }
            if endpoint == "release":
                return {
                    "releases": [
                        {
                            "id": rel1,
                            "score": 100,
                            "title": "Discovery",
                            "status": "Official",
                            "date": "2001-03-12",
                            "country": "FR",
                            "track-count": 14,
                            "artist-credit": [{"artist": {"name": "Daft Punk"}}],
                            "label-info": [{"label": {"name": "Virgin"}}],
                            "media": [{"position": 1, "format": "CD", "track-count": 14}],
                        }
                    ]
                }
            return None

        # 1. Single-file recording search makes 1 HTTP call and includes complete single-track preview
        with mock.patch.object(helper, "_mb_get_json", side_effect=fake_mb):
            rec_out = helper.cmd_search(
                {
                    "files": ["/uploads/01.flac"],
                    "currentTags": [{"path": "/uploads/01.flac", "filename": "01.flac", "duration": 320}],
                    "artist": "Daft Punk",
                    "title": "One More Time",
                    "limit": 15,
                }
            )
        self.assertEqual(len(calls), 1)
        self.assertEqual(calls[0][0], "recording")
        self.assertEqual(len(rec_out["candidates"]), 1)
        rc = rec_out["candidates"][0]
        self.assertEqual(rc["id"], rel1)
        self.assertEqual(rc["album"], "Discovery")
        self.assertEqual(rc["coverUrl"], f"https://coverartarchive.org/release/{rel1}/front-250")
        self.assertEqual(len(rc["tracks"]), 1)
        self.assertEqual(rc["tracks"][0]["after"]["mbRecordingId"], rec1)
        self.assertEqual(rc["tracks"][0]["after"]["mbReleaseId"], rel1)
        self.assertGreaterEqual(rc["confidence"], 90.0)

        # 2. Multi-file release search makes 1 HTTP call with properly escaped Lucene query
        calls.clear()
        with mock.patch.object(helper, "_mb_get_json", side_effect=fake_mb):
            rel_out = helper.cmd_search(
                {
                    "files": ["/alb/01.flac", "/alb/02.flac"],
                    "artist": 'Daft "Punk"',
                    "album": "Discovery",
                    "limit": 50,  # Should be clamped to 25
                }
            )
        self.assertEqual(len(calls), 1)
        self.assertEqual(calls[0][0], "release")
        assert calls[0][1] is not None
        self.assertEqual(calls[0][1]["limit"], 25)
        self.assertIn(r'artist:"Daft \"Punk\""', str(calls[0][1]["query"]))
        self.assertIn('release:"Discovery"', str(calls[0][1]["query"]))
        self.assertEqual(len(rel_out["candidates"]), 1)
        cand = rel_out["candidates"][0]
        self.assertEqual(cand["id"], rel1)
        self.assertEqual(cand["album"], "Discovery")
        self.assertEqual(cand["artist"], "Daft Punk")
        self.assertEqual(cand["year"], 2001)
        self.assertEqual(cand["country"], "FR")
        self.assertEqual(cand["media"], "CD")
        self.assertEqual(cand["label"], "Virgin")
        self.assertEqual(cand["trackCount"], 14)
        self.assertEqual(cand["dataSource"], "MusicBrainz")
        self.assertEqual(cand["tracks"], [])


class TestPicardOverhaul(unittest.TestCase):
    def test_multilingual_various_artists_and_mbid(self) -> None:
        va_names = [
            "Various Artists",
            "VA",
            "V/A",
            "V.A.",
            "Verschiedene Interpreten",
            "Artistes variés",
            "Artistes varies",
            "Varios Artistas",
            "Artisti Vari",
            "群星",
            "オムニバス",
            "여러 아티스트",
        ]
        for name in va_names:
            self.assertTrue(helper._is_various_artists(name), f"Expected VA for {name!r}")

        # Canonical MusicBrainz Various Artists MBID
        self.assertTrue(
            helper._is_various_artists(
                "Some Localized Name", mbid="89ad4ac3-39f7-470e-963a-56509c546377"
            )
        )
        # Normal artists must not be treated as VA
        for artist in ("Gwen Stefani", "Daft Punk", "なきそ", "¿?shimon"):
            self.assertFalse(helper._is_various_artists(artist), f"Unexpected VA for {artist!r}")

    def test_extract_acoustid_releases_preserves_compilation_without_artist_copy(self) -> None:
        rec = {
            "id": "rec-1",
            "title": "What You Waiting For?",
            "duration": 221,
            "artists": [{"name": "Gwen Stefani"}],
            "releasegroups": [
                {
                    "id": "rg-comp",
                    "title": "Break Up Anthems",
                    "type": "Album",
                    "secondarytypes": ["Compilation"],
                    # AcoustID often omits rg.artists on compilations
                    "releases": [{"id": "rel-comp", "title": "Break Up Anthems"}],
                },
                {
                    "id": "rg-studio",
                    "title": "Love. Angel. Music. Baby.",
                    "type": "Album",
                    "secondarytypes": [],
                    "releases": [{"id": "rel-studio", "title": "Love. Angel. Music. Baby."}],
                },
            ],
        }
        extracted = helper._extract_acoustid_releases(rec)
        by_id = {r["id"]: r for r in extracted}
        # Compilation must NOT inherit Gwen Stefani as release artist
        self.assertEqual(by_id["rel-comp"].get("artists", []), [])
        self.assertTrue(helper._release_is_compilation(by_id["rel-comp"]))
        # Studio album keeps Gwen Stefani and preserves release-group ID
        self.assertEqual(by_id["rel-studio"]["artists"], [{"name": "Gwen Stefani"}])
        self.assertEqual(by_id["rel-studio"]["release-group"]["id"], "rg-studio")
        self.assertFalse(helper._release_is_compilation(by_id["rel-studio"]))

    def test_gwen_stefani_acoustid_ranks_studio_album_over_va_compilations_and_single(self) -> None:
        before = {
            "path": "/music/Gwen Stefani - What You Waiting For.flac",
            "filename": "Gwen Stefani - What You Waiting For.flac",
            "title": "What You Waiting For?",
            "artist": "Gwen Stefani",
            "artists": ["Gwen Stefani"],
            "album": "Love. Angel. Music. Baby.",
            "albumArtist": "Gwen Stefani",
            "albumArtists": ["Gwen Stefani"],
            "genre": "Pop",
            "year": 2020,
            "track": 1,
            "trackTotal": 12,
            "disc": 1,
            "discTotal": 1,
            "duration": 221,
            "format": "flac",
        }

        rel_comp1 = "11111111-0000-0000-0000-000000000001"
        rel_comp2 = "11111111-0000-0000-0000-000000000002"
        rel_comp3 = "11111111-0000-0000-0000-000000000003"
        rel_comp4 = "11111111-0000-0000-0000-000000000004"
        rel_single = "22222222-0000-0000-0000-000000000005"
        rel_studio = "33333333-0000-0000-0000-000000000006"

        # AcoustID returns 4 VA compilations at 0.99, a Single at 0.97, and the Studio Album at #6 (0.96)
        lookup_result = {
            "duration": 221.0,
            "fingerprint": "AQAAgwen",
            "results": [
                {
                    "id": "aid-comp",
                    "score": 0.99,
                    "recordings": [
                        {
                            "id": "rec-c1",
                            "title": "What You Waiting For?",
                            "duration": 221,
                            "artists": [{"name": "Gwen Stefani"}],
                            "releasegroups": [
                                {
                                    "id": "rg-c1",
                                    "title": "Break Up Anthems",
                                    "type": "Album",
                                    "secondarytypes": ["Compilation"],
                                    "releases": [{"id": rel_comp1, "title": "Break Up Anthems", "date": {"year": 2020}}],
                                }
                            ],
                        },
                        {
                            "id": "rec-c2",
                            "title": "What You Waiting For?",
                            "duration": 221,
                            "artists": [{"name": "Gwen Stefani"}],
                            "releasegroups": [
                                {
                                    "id": "rg-c2",
                                    "title": "So Fresh: The #1 Hits",
                                    "type": "Album",
                                    "secondarytypes": ["Compilation"],
                                    "releases": [{"id": rel_comp2, "title": "So Fresh: The #1 Hits", "date": {"year": 2005}}],
                                }
                            ],
                        },
                        {
                            "id": "rec-c3",
                            "title": "What You Waiting For?",
                            "duration": 221,
                            "artists": [{"name": "Gwen Stefani"}],
                            "releasegroups": [
                                {
                                    "id": "rg-c3",
                                    "title": "Now That's What I Call Music! 18",
                                    "type": "Album",
                                    "secondarytypes": ["Compilation"],
                                    "releases": [{"id": rel_comp3, "title": "Now That's What I Call Music! 18", "date": {"year": 2005}}],
                                }
                            ],
                        },
                        {
                            "id": "rec-c4",
                            "title": "What You Waiting For?",
                            "duration": 221,
                            "artists": [{"name": "Gwen Stefani"}],
                            "releasegroups": [
                                {
                                    "id": "rg-c4",
                                    "title": "Pop Hits 2005",
                                    "type": "Album",
                                    "secondarytypes": ["Compilation"],
                                    "releases": [{"id": rel_comp4, "title": "Pop Hits 2005", "date": {"year": 2005}}],
                                }
                            ],
                        },
                    ],
                },
                {
                    "id": "aid-single",
                    "score": 0.97,
                    "recordings": [
                        {
                            "id": "rec-single",
                            "title": "What You Waiting For?",
                            "duration": 221,
                            "artists": [{"name": "Gwen Stefani"}],
                            "releasegroups": [
                                {
                                    "id": "rg-single",
                                    "title": "What You Waiting For?",
                                    "type": "Single",
                                    "secondarytypes": [],
                                    "artists": [{"name": "Gwen Stefani"}],
                                    "releases": [{"id": rel_single, "title": "What You Waiting For?", "date": {"year": 2004}}],
                                }
                            ],
                        }
                    ],
                },
                {
                    "id": "aid-studio",
                    "score": 0.96,
                    "recordings": [
                        {
                            "id": "rec-studio",
                            "title": "What You Waiting For?",
                            "duration": 221,
                            "artists": [{"name": "Gwen Stefani"}],
                            "releasegroups": [
                                {
                                    "id": "rg-studio",
                                    "title": "Love. Angel. Music. Baby.",
                                    "type": "Album",
                                    "secondarytypes": [],
                                    "artists": [{"name": "Gwen Stefani"}],
                                    "releases": [{"id": rel_studio, "title": "Love. Angel. Music. Baby.", "date": {"year": 2004}}],
                                }
                            ],
                        }
                    ],
                },
            ],
        }

        mb_releases = {
            rel_comp1: {
                "id": rel_comp1,
                "title": "Break Up Anthems",
                "status": "Official",
                "date": "2020-02-14",
                "artist-credit": [{"artist": {"id": helper.VARIOUS_ARTISTS_MBID, "name": "Various Artists"}}],
                "release-group": {"id": "rg-c1", "primary-type": "Album", "secondary-types": ["Compilation"]},
                "media": [{"position": 1, "format": "Digital Media", "track-count": 40, "tracks": [{"position": 5, "title": "What You Waiting For?", "length": 221000, "recording": {"id": "rec-c1", "title": "What You Waiting For?"}}]}],
            },
            rel_comp2: {
                "id": rel_comp2,
                "title": "So Fresh: The #1 Hits",
                "status": "Official",
                "date": "2005-03-01",
                "artist-credit": [{"artist": {"id": helper.VARIOUS_ARTISTS_MBID, "name": "Various Artists"}}],
                "release-group": {"id": "rg-c2", "primary-type": "Album", "secondary-types": ["Compilation"]},
                "media": [{"position": 1, "format": "CD", "track-count": 36, "tracks": [{"position": 12, "title": "What You Waiting For?", "length": 221000, "recording": {"id": "rec-c2", "title": "What You Waiting For?"}}]}],
            },
            rel_comp3: {
                "id": rel_comp3,
                "title": "Now That's What I Call Music! 18",
                "status": "Official",
                "date": "2005-03-22",
                "artist-credit": [{"artist": {"id": helper.VARIOUS_ARTISTS_MBID, "name": "Various Artists"}}],
                "release-group": {"id": "rg-c3", "primary-type": "Album", "secondary-types": ["Compilation"]},
                "media": [{"position": 1, "format": "CD", "track-count": 20, "tracks": [{"position": 4, "title": "What You Waiting For?", "length": 221000, "recording": {"id": "rec-c3", "title": "What You Waiting For?"}}]}],
            },
            rel_comp4: {
                "id": rel_comp4,
                "title": "Pop Hits 2005",
                "status": "Official",
                "date": "2005-06-01",
                "artist-credit": [{"artist": {"id": helper.VARIOUS_ARTISTS_MBID, "name": "Various Artists"}}],
                "release-group": {"id": "rg-c4", "primary-type": "Album", "secondary-types": ["Compilation"]},
                "media": [{"position": 1, "format": "CD", "track-count": 32, "tracks": [{"position": 8, "title": "What You Waiting For?", "length": 221000, "recording": {"id": "rec-c4", "title": "What You Waiting For?"}}]}],
            },
            rel_single: {
                "id": rel_single,
                "title": "What You Waiting For?",
                "status": "Official",
                "date": "2004-09-28",
                "country": "US",
                "artist-credit": [{"artist": {"name": "Gwen Stefani"}}],
                "release-group": {"id": "rg-single", "primary-type": "Single", "secondary-types": []},
                "media": [{"position": 1, "format": "CD", "track-count": 2, "tracks": [{"position": 1, "title": "What You Waiting For?", "length": 221000, "recording": {"id": "rec-single", "title": "What You Waiting For?"}}]}],
            },
            rel_studio: {
                "id": rel_studio,
                "title": "Love. Angel. Music. Baby.",
                "status": "Official",
                "date": "2004-11-23",
                "country": "US",
                "artist-credit": [{"artist": {"name": "Gwen Stefani"}}],
                "release-group": {"id": "rg-studio", "primary-type": "Album", "secondary-types": []},
                "media": [{"position": 1, "format": "CD", "track-count": 12, "tracks": [{"position": 1, "title": "What You Waiting For?", "length": 221000, "recording": {"id": "rec-studio", "title": "What You Waiting For?"}}]}],
            },
        }

        with mock.patch.object(helper, "_fetch_mb_release", side_effect=lambda rid, _cache: mb_releases.get(rid)):
            cands = helper._resolve_acoustid_singleton_candidates(
                before=before,
                lookup_result=lookup_result,
                singleton_template="$artist/$title",
                release_cache={},
            )

        self.assertGreaterEqual(len(cands), 3)
        # Studio album (recording #6!) MUST rank #1
        self.assertEqual(cands[0]["id"], rel_studio)
        self.assertEqual(cands[0]["album"], "Love. Angel. Music. Baby.")
        self.assertGreaterEqual(cands[0]["confidence"], 95.0)
        # Official single ranks #2
        self.assertEqual(cands[1]["id"], rel_single)
        # Every VA compilation is heavily penalized well below 85%
        for c in cands:
            if c["id"] in (rel_comp1, rel_comp2, rel_comp3, rel_comp4):
                self.assertLess(c["confidence"], 78.0, f"VA compilation {c['album']} scored too high: {c['confidence']}")

    def test_cmd_identify_triggers_metadata_fallback_when_acoustid_only_returns_compilations(self) -> None:
        with tempfile.TemporaryDirectory() as tmpdir:
            fpath = os.path.join(tmpdir, "01 - What You Waiting For.flac")
            with open(fpath, "wb") as f:
                f.write(b"fake")

            before = {
                "path": fpath,
                "filename": os.path.basename(fpath),
                "title": "What You Waiting For?",
                "artist": "Gwen Stefani",
                "artists": ["Gwen Stefani"],
                "album": "Love. Angel. Music. Baby.",
                "albumArtist": "Gwen Stefani",
                "albumArtists": ["Gwen Stefani"],
                "genre": "Pop",
                "year": 2020,
                "track": 1,
                "trackTotal": 12,
                "disc": 1,
                "discTotal": 1,
                "duration": 221,
                "format": "flac",
            }
            rel_comp = "11111111-1111-1111-1111-111111111199"
            rel_studio = "33333333-3333-3333-3333-333333333399"
            rec_studio = "44444444-4444-4444-4444-444444444499"

            fake_lookup = {
                "duration": 221.0,
                "fingerprint": "fp",
                "results": [
                    {
                        "id": "aid-only-comp",
                        "score": 0.99,
                        "recordings": [
                            {
                                "id": "rec-c1",
                                "title": "What You Waiting For?",
                                "duration": 221,
                                "artists": [{"name": "Gwen Stefani"}],
                                "releasegroups": [
                                    {
                                        "id": "rg-c1",
                                        "title": "Break Up Anthems",
                                        "type": "Album",
                                        "secondarytypes": ["Compilation"],
                                        "releases": [{"id": rel_comp, "title": "Break Up Anthems"}],
                                    }
                                ],
                            }
                        ],
                    }
                ],
            }

            mb_full_releases = {
                rel_comp: {
                    "id": rel_comp,
                    "title": "Break Up Anthems",
                    "status": "Official",
                    "date": "2020-02-14",
                    "artist-credit": [{"artist": {"id": helper.VARIOUS_ARTISTS_MBID, "name": "Various Artists"}}],
                    "release-group": {"id": "rg-c1", "primary-type": "Album", "secondary-types": ["Compilation"]},
                    "media": [{"position": 1, "format": "Digital Media", "track-count": 40, "tracks": [{"position": 5, "title": "What You Waiting For?", "length": 221000, "recording": {"id": "rec-c1", "title": "What You Waiting For?"}}]}],
                },
                rel_studio: {
                    "id": rel_studio,
                    "title": "Love. Angel. Music. Baby.",
                    "status": "Official",
                    "date": "2004-11-23",
                    "country": "US",
                    "artist-credit": [{"artist": {"name": "Gwen Stefani"}}],
                    "release-group": {"id": "rg-studio", "primary-type": "Album", "secondary-types": []},
                    "media": [{"position": 1, "format": "CD", "track-count": 12, "tracks": [{"position": 1, "title": "What You Waiting For?", "length": 221000, "recording": {"id": rec_studio, "title": "What You Waiting For?"}}]}],
                },
            }

            seen_queries: list[str] = []

            def fake_mb_get(endpoint: str, params: dict[str, object] | None = None) -> dict[str, object] | None:
                if endpoint == "recording" and params:
                    q = str(params.get("query", ""))
                    seen_queries.append(q)
                    if 'release:"Love. Angel. Music. Baby."' in q:
                        return {
                            "recordings": [
                                {
                                    "id": rec_studio,
                                    "score": 100,
                                    "title": "What You Waiting For?",
                                    "length": 221000,
                                    "artist-credit": [{"artist": {"name": "Gwen Stefani"}}],
                                    "releases": [mb_full_releases[rel_studio]],
                                }
                            ]
                        }
                    return {"recordings": []}
                if endpoint.startswith("release/"):
                    return mb_full_releases.get(endpoint.split("/", 1)[1])
                return None

            fake_item = types.SimpleNamespace(path=fpath.encode("utf-8"), title=before["title"], artist=before["artist"])
            beets_mod = types.ModuleType("beets")
            beets_autotag = types.ModuleType("beets.autotag")
            beets_autotag.tag_album = lambda _x: ("", "", [], None)
            beets_autotag.tag_item = lambda _x: ([], None)
            beets_library = types.ModuleType("beets.library")
            beets_library.Item = types.SimpleNamespace(from_path=lambda _p: fake_item)
            beets_mod.autotag = beets_autotag
            beets_mod.library = beets_library

            with (
                mock.patch.dict(
                    sys.modules,
                    {"beets": beets_mod, "beets.autotag": beets_autotag, "beets.library": beets_library},
                ),
                mock.patch.object(helper, "_configure_beets"),
                mock.patch.object(helper, "read_mediafile_tags", return_value=before),
                mock.patch.object(helper.shutil, "which", return_value="/usr/bin/fpcalc"),
                mock.patch.object(helper, "_acoustid_lookup_file", return_value=fake_lookup),
                mock.patch.object(helper, "_mb_get_json", side_effect=fake_mb_get),
            ):
                out = helper.cmd_identify({"files": [fpath], "useAcoustID": True})

            # Metadata fallback MUST have run with an album-targeted Lucene query
            self.assertTrue(
                any('release:"Love. Angel. Music. Baby."' in q for q in seen_queries),
                f"Expected album-targeted query in {seen_queries!r}",
            )
            cands = out["candidates"]
            self.assertGreaterEqual(len(cands), 2)
            # Studio album found by metadata fallback MUST rank #1 over the VA compilation!
            self.assertEqual(cands[0]["id"], rel_studio)
            self.assertEqual(cands[0]["album"], "Love. Angel. Music. Baby.")
            self.assertGreaterEqual(cands[0]["confidence"], 90.0)
            comp_cands = [c for c in cands if c["id"] == rel_comp]
            self.assertEqual(len(comp_cands), 1)
            self.assertLess(comp_cands[0]["confidence"], 78.0)

    def test_tier1_isrc_and_barcode_boosts(self) -> None:
        # 1. ISRC query in _search_mb_recordings + Tier-1 confidence boost vs mismatch cap
        queries: list[str] = []

        def fake_mb(endpoint: str, params: dict[str, object] | None = None) -> dict[str, object] | None:
            if endpoint == "recording" and params:
                queries.append(str(params.get("query", "")))
            return {"recordings": []}

        with mock.patch.object(helper, "_mb_get_json", side_effect=fake_mb):
            helper._search_mb_recordings("What You Waiting For?", "Gwen Stefani", isrc="US-IR1-04-00612")
        self.assertTrue(any("isrc:USIR10400612" in q for q in queries))

        before_isrc = {"title": "Track", "artist": "Artist", "isrc": "US-IR1-04-00612"}
        conf_match = helper.score_metadata_confidence(
            query_title="Track",
            query_artist="Artist",
            cand_title="Track",
            cand_artists=["Artist"],
            actual_dur=200.0,
            cand_dur=200.0,
            before=before_isrc,
            recording={"id": "r1", "isrcs": ["USIR10400612"]},
        )
        conf_mismatch = helper.score_metadata_confidence(
            query_title="Track",
            query_artist="Artist",
            cand_title="Track",
            cand_artists=["Artist"],
            actual_dur=200.0,
            cand_dur=200.0,
            before=before_isrc,
            recording={"id": "r1", "isrcs": ["GBAYE0000999"]},
        )
        self.assertGreater(conf_match, conf_mismatch + 15.0)

        # 2. Barcode (12-digit UPC vs 13-digit EAN) prefers exact reissue over earlier release
        rel_early = {
            "id": "rel-early",
            "title": "Love. Angel. Music. Baby.",
            "status": "Official",
            "date": "2004-11-23",
            "barcode": "0602498643105",
            "artist-credit": [{"artist": {"name": "Gwen Stefani"}}],
            "release-group": {"primary-type": "Album", "secondary-types": []},
        }
        rel_reissue = {
            "id": "rel-reissue",
            "title": "Love. Angel. Music. Baby.",
            "status": "Official",
            "date": "2019-11-22",
            "barcode": "0602508123456",
            "artist-credit": [{"artist": {"name": "Gwen Stefani"}}],
            "release-group": {"primary-type": "Album", "secondary-types": []},
        }
        best = helper.select_best_release(
            [rel_early, rel_reissue],
            before={"barcode": "602508123456"},  # 12-digit UPC matching 13-digit EAN
        )
        self.assertIsNotNone(best)
        assert best is not None
        self.assertEqual(best["id"], "rel-reissue")

    def test_gross_length_mismatch_discriminator(self) -> None:
        self.assertEqual(helper._gross_length_mismatch_multiplier(200.0, 260.0), 1.0)
        mid = helper._gross_length_mismatch_multiplier(200.0, 530.0)  # 330s diff -> halfway
        self.assertAlmostEqual(mid, 0.65, places=2)
        self.assertEqual(helper._gross_length_mismatch_multiplier(200.0, 900.0), 0.3)

        # 30s snippet vs 12-minute live medley cannot ride an exact title/artist match
        conf_medley = helper.score_metadata_confidence(
            query_title="Bohemian Rhapsody",
            query_artist="Queen",
            cand_title="Bohemian Rhapsody",
            cand_artists=["Queen"],
            actual_dur=30.0,
            cand_dur=720.0,
            mb_search_score=100,
        )
        self.assertLess(conf_medley, 25.0)

    def test_version_qualifier_studio_vs_remix_live_instrumental(self) -> None:
        studio_sim = helper._title_similarity("What You Waiting For?", "What You Waiting For?")
        remix_sim = helper._title_similarity(
            "What You Waiting For?", "What You Waiting For? (Jacques Lu Cont's TWD Mix)"
        )
        live_sim = helper._title_similarity("What You Waiting For?", "What You Waiting For? (Live)")
        inst_sim = helper._title_similarity(
            "What You Waiting For?", "What You Waiting For? (Instrumental)"
        )
        self.assertEqual(studio_sim, 1.0)
        self.assertLess(remix_sim, 0.72)
        self.assertLess(live_sim, 0.78)
        self.assertLess(inst_sim, 0.62)

        # Matching qualifiers incur no penalty
        live_to_live = helper._title_similarity(
            "What You Waiting For? (Live)", "What You Waiting For? (Live)"
        )
        self.assertEqual(live_to_live, 1.0)


if __name__ == "__main__":
    unittest.main()
