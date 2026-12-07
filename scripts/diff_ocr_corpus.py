#!/usr/bin/env python3
"""B-03 OCR & PDF Corpus Certification Harness (Python baseline vs Go live HTTP differential + lifecycle).

Generates a deterministic, multi-document corpus across all 15 required categories in
`~/.cache/esas-fsa-testdata/ocr_corpus/` (outside the repo), starts both the Python
baseline and Go `cmd/fsa --role ocr` on loopback with identical configuration, executes every
differential case, runs Go operational lifecycle verification (timeout, mid-flight client
cancellation, concurrent worker exit, temp dir cleanup), and saves structured results to
`docs/evidence/ocr_pdf_corpus.json`.
"""

from __future__ import annotations

import argparse
import base64
import concurrent.futures
import hashlib
import io
import json
import os
import re
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import zlib
from dataclasses import dataclass, field
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

import httpx
import numpy as np
from PIL import Image, ImageDraw, ImageFont

REPO_ROOT = Path(__file__).resolve().parent.parent
PY_REPO = (REPO_ROOT.parent / "supports").resolve()
PY_BIN = PY_REPO / ".venv" / "bin" / "python"
GO_BIN = REPO_ROOT / "bin" / "fsa"
PDFIUM_WORKER = REPO_ROOT / "bin" / "native" / "fsa-pdfium-worker"
TESSDATA_DIR = REPO_ROOT / "models" / "ocr" / "tessdata"
TESSERACT_BIN = Path("/opt/homebrew/bin/tesseract")
CORPUS_DIR = Path.home() / ".cache/esas-fsa-testdata/ocr_corpus"
EVIDENCE_PATH = REPO_ROOT / "docs" / "evidence" / "ocr_pdf_corpus.json"

API_KEY = "testkey"
MAX_UPLOAD_BYTES = 524_288  # 512 KiB
MAX_PDF_PAGES = 6

PAGE_W, PAGE_H = 612, 792  # US Letter in PDF points

# AES-256 password-protected PDF (user password "userpw", owner "ownerpw") from supports/tests/ocr_samples.py
PASSWORD_PROTECTED_PDF = base64.b64decode(
    "JVBERi0xLjcKJb/3ov4KMSAwIG9iago8PCAvRXh0ZW5zaW9ucyA8PCAvQURCRSA8PCAvQmFzZVZlcnNpb24g"
    "LzEuNyAvRXh0ZW5zaW9uTGV2ZWwgOCA+PiA+PiAvUGFnZXMgMiAwIFIgL1R5cGUgL0NhdGFsb2cgPj4KZW5k"
    "b2JqCjIgMCBvYmoKPDwgL0NvdW50IDEgL0tpZHMgWyAzIDAgUiBdIC9UeXBlIC9QYWdlcyA+PgplbmRvYmoK"
    "MyAwIG9iago8PCAvQ29udGVudHMgNCAwIFIgL01lZGlhQm94IFsgMCAwIDYxMiA3OTIgXSAvUGFyZW50IDIg"
    "MCBSIC9SZXNvdXJjZXMgPDwgL0ZvbnQgPDwgL0YxIDUgMCBSID4+ID4+IC9UeXBlIC9QYWdlID4+CmVuZG9i"
    "ago0IDAgb2JqCjw8IC9MZW5ndGggOTYgL0ZpbHRlciAvRmxhdGVEZWNvZGUgPj4Kc3RyZWFtCj+D0JKZwL3/"
    "bllHGnDm2vVdY/4QEqMTFlfEK2x8dLnG0UmmM1i4WFP0neGEVYNYgo3uIVQ4fOX6xag1hSenQM1nHMbF87sX"
    "OD/GGJzd6WYvsHGW001E5JkjywifBmbqxmVuZHN0cmVhbQplbmRvYmoKNSAwIG9iago8PCAvQmFzZUZvbnQg"
    "L0hlbHZldGljYSAvU3VidHlwZSAvVHlwZTEgL1R5cGUgL0ZvbnQgPj4KZW5kb2JqCjYgMCBvYmoKPDwgL0NG"
    "IDw8IC9TdGRDRiA8PCAvQXV0aEV2ZW50IC9Eb2NPcGVuIC9DRk0gL0FFU1YzIC9MZW5ndGggMzIgPj4gPj4g"
    "L0ZpbHRlciAvU3RhbmRhcmQgL0xlbmd0aCAyNTYgL08gPDExYjYwNjJkM2E3YmJmY2RmMzI3ZWIwMzI0ZGM1"
    "MDA2N2YyZDhiNjU4YzM5MDQxOTE5NTAxOTNiNzllMjJkOTI5NmM3YmEwN2I4Y2M0M2ZkMjM4MmEwM2M4MDU3"
    "NzBkOD4gL09FIDw5NjY3MjJiMTU3NjkwZDhjODcxZGU3OWQzOTE0MGQ2OWMyOTAyOTIxZjdkZTNlMmU4YjBk"
    "NGJiOGEyNzc3YzAwPiAvUCAtNCAvUGVybXMgPDk4ODBmNmI0ODdjNmYxZTU4MmU1ZDljNzI2Y2Q1MTI3PiAv"
    "UiA2IC9TdG1GIC9TdGRDRiAvU3RyRiAvU3RkQ0YgL1UgPGZmNDQ0YmY0MDE5YWRhNGJjMDA3NTg3MTA1YTU4"
    "ZTNjMWNiYTY5ZjYwMjc3NzNjYTlmNDNkZTIyM2ExMjdmNDlmZGM3NWNkMTFmOGUzY2NkMGEzODE4ZjQ1M2Ri"
    "YmIwZT4gL1VFIDw4YThjN2FkYTY5Y2U5NmMxNDRjZmE0NWE4MWVjYzFlYTFmODE5ZTgwZWEyMzUwNWQyNjI1"
    "Y2JjYTJkYjEyMDEwPiAvViA1ID4+CmVuZG9iagp4cmVmCjAgNwowMDAwMDAwMDAwIDY1NTM1IGYgCjAwMDAw"
    "MDAwMTUgMDAwMDAgbiAKMDAwMDAwMDEzMCAwMDAwMCBuIAowMDAwMDAwMTg5IDAwMDAwIG4gCjAwMDAwMDAz"
    "MTcgMDAwMDAgbiAKMDAwMDAwMDQ4MyAwMDAwMCBuIAowMDAwMDAwNTUzIDAwMDAwIG4gCnRyYWlsZXIgPDwg"
    "L1Jvb3QgMSAwIFIgL1NpemUgNyAvSUQgWzxmNzRlOGU3ZjRkMTdiYmY1ZDllODNlODAxZjJlZTU4NT48Zjc0"
    "ZThlN2Y0ZDE3YmJmNWQ5ZTgzZTgwMWYyZWU1ODU+XSAvRW5jcnlwdCA2IDAgUiA+PgpzdGFydHhyZWYKMTEw"
    "MAolJUVPRgo="
)


# ---------------------------------------------------------------------------
# Deterministic synthetic document builders
# ---------------------------------------------------------------------------

def render_text_image(
    lines: list[str],
    *,
    size: tuple[int, int] = (1400, 900),
    font_px: int = 44,
    ink: int = 0,
    paper: int = 255,
    margin: int = 70,
    line_gap: float = 1.9,
) -> np.ndarray:
    img = Image.new("L", size, paper)
    draw = ImageDraw.Draw(img)
    font = ImageFont.load_default(size=font_px)
    for idx, line in enumerate(lines):
        draw.text((margin, margin + int(idx * font_px * line_gap)), line, fill=ink, font=font)
    return np.asarray(img, dtype=np.uint8)


def make_low_contrast(arr: np.ndarray, *, ink: int = 155, paper: int = 195) -> np.ndarray:
    scaled = ink + (arr.astype(np.float32) / 255.0) * (paper - ink)
    return np.clip(np.rint(scaled), 0, 255).astype(np.uint8)


def rotate_image_ccw(arr: np.ndarray, degrees: int) -> np.ndarray:
    turned = Image.fromarray(arr).rotate(degrees, expand=True, fillcolor=255, resample=Image.BICUBIC)
    return np.asarray(turned, dtype=np.uint8)


def encode_image(arr: np.ndarray, fmt: str, *, mode: str | None = None) -> bytes:
    img = Image.fromarray(arr)
    if mode:
        img = img.convert(mode)
    buf = io.BytesIO()
    img.save(buf, format=fmt)
    return buf.getvalue()


def make_rgba_transparent_png(lines: list[str]) -> bytes:
    base = render_text_image(lines)
    rgba = np.zeros((*base.shape, 4), dtype=np.uint8)
    rgba[..., 3] = 255 - base
    return encode_image(rgba, "PNG")


@dataclass
class PdfPageSpec:
    text: list[str] = field(default_factory=list)
    image: np.ndarray | None = None
    image_box: tuple[float, float, float, float] | None = None
    rotate: int = 0
    text_origin: tuple[float, float] = (72, 700)
    font_size: float = 14
    leading: float = 22
    media: tuple[float, float] = (PAGE_W, PAGE_H)
    crop: tuple[float, float, float, float] | None = None
    to_unicode: dict[int, str] | None = None  # code byte -> what the text layer claims it is
    form_image: bool = False                  # the picture sits inside a form XObject
    annotation: str | None = None             # a stamp whose appearance draws this


def _pdf_escape(text: str) -> bytes:
    raw = text.encode("latin-1", errors="replace")
    raw = raw.replace(b"\\", b"\\\\").replace(b"(", b"\\(").replace(b")", b"\\)")
    return b"".join(b"\\%03o" % b if b < 0x20 else bytes([b]) for b in raw)


def build_pdf(pages: list[PdfPageSpec]) -> bytes:
    objects: list[bytes] = []

    def add(body: bytes) -> int:
        objects.append(body)
        return len(objects)

    catalog = add(b"")
    tree = add(b"")
    font = add(b"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
    kids: list[int] = []

    for page in pages:
        content = b""
        resources = f"/Font << /F1 {font} 0 R >>"
        if page.image is not None:
            height, width = page.image.shape
            stream = zlib.compress(page.image.tobytes(), level=6)
            pic_obj = add(
                (
                    f"<< /Type /XObject /Subtype /Image /Width {width} /Height {height} "
                    f"/ColorSpace /DeviceGray /BitsPerComponent 8 /Filter /FlateDecode "
                    f"/Length {len(stream)} >>\nstream\n"
                ).encode()
                + stream
                + b"\nendstream"
            )
            x, y, w, h = page.image_box or (0, 0, *page.media)
            draw = f"q {w} 0 0 {h} {x} {y} cm /Im1 Do Q\n"
            if page.form_image:
                inner = draw.encode()
                form_obj = add(
                    f"<< /Type /XObject /Subtype /Form /BBox [0 0 {page.media[0]} {page.media[1]}] "
                    f"/Resources << /XObject << /Im1 {pic_obj} 0 R >> >> /Length {len(inner)} >>\nstream\n".encode()
                    + inner + b"endstream"
                )
                content += b"q /Fm1 Do Q\n"
                resources += f" /XObject << /Fm1 {form_obj} 0 R >>"
            else:
                content += draw.encode()
                resources += f" /XObject << /Im1 {pic_obj} 0 R >>"

        face = "F1"
        if page.to_unicode:
            pairs = "".join(
                f"<{code:02X}> <{value.encode('utf-16-be', 'surrogatepass').hex().upper()}>\n"
                for code, value in page.to_unicode.items()
            )
            cmap = (
                "/CIDInit /ProcSet findresource begin 12 dict begin begincmap\n"
                "/CMapName /Test def /CMapType 2 def\n"
                "1 begincodespacerange <00> <FF> endcodespacerange\n"
                f"{len(page.to_unicode)} beginbfchar\n{pairs}endbfchar\n"
                "endcmap CMapName currentdict /CMap defineresource pop end end\n"
            ).encode()
            cmap_obj = add(f"<< /Length {len(cmap)} >>\nstream\n".encode() + cmap + b"endstream")
            mapped = add(f"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /ToUnicode {cmap_obj} 0 R >>".encode())
            resources = resources.replace(f"/F1 {font} 0 R", f"/F1 {font} 0 R /F2 {mapped} 0 R")
            face = "F2"

        for idx, line in enumerate(page.text):
            x, y = page.text_origin
            content += (
                f"BT /{face} {page.font_size:g} Tf {x:g} {y - idx * page.leading:g} Td (".encode()
                + _pdf_escape(line)
                + b") Tj ET\n"
            )

        body = add(f"<< /Length {len(content)} >>\nstream\n".encode() + content + b"endstream")
        rot = f" /Rotate {page.rotate}" if page.rotate else ""
        if page.crop:
            rot += " /CropBox [%g %g %g %g]" % page.crop
        if page.annotation:
            look = f"BT /F1 28 Tf 4 12 Td ({page.annotation}) Tj ET\n".encode()
            look_obj = add(
                f"<< /Type /XObject /Subtype /Form /BBox [0 0 460 40] /Resources << /Font << /F1 {font} 0 R >> >> "
                f"/Length {len(look)} >>\nstream\n".encode() + look + b"endstream"
            )
            stamp = add(f"<< /Type /Annot /Subtype /Stamp /Rect [72 300 532 340] /F 4 /AP << /N {look_obj} 0 R >> >>".encode())
            rot += f" /Annots [{stamp} 0 R]"
        kids.append(
            add(
                (
                    f"<< /Type /Page /Parent {tree} 0 R /MediaBox [0 0 {page.media[0]:g} {page.media[1]:g}]{rot} "
                    f"/Resources << {resources} >> /Contents {body} 0 R >>"
                ).encode()
            )
        )

    objects[catalog - 1] = f"<< /Type /Catalog /Pages {tree} 0 R >>".encode()
    refs = " ".join(f"{k} 0 R" for k in kids)
    objects[tree - 1] = f"<< /Type /Pages /Kids [{refs}] /Count {len(kids)} >>".encode()

    out = bytearray(b"%PDF-1.4\n")
    offsets: list[int] = []
    for num, body in enumerate(objects, start=1):
        offsets.append(len(out))
        out += f"{num} 0 obj\n".encode() + body + b"\nendobj\n"

    xref = len(out)
    out += f"xref\n0 {len(objects) + 1}\n0000000000 65535 f \n".encode()
    for off in offsets:
        out += f"{off:010d} 00000 n \n".encode()
    trailer = f"<< /Size {len(objects) + 1} /Root {catalog} 0 R >>"
    out += f"trailer\n{trailer}\nstartxref\n{xref}\n%%EOF\n".encode()
    return bytes(out)


def generate_corpus(corpus_dir: Path) -> dict[str, dict[str, Any]]:
    """Create deterministic fixtures for all 15 required categories and write manifest.json."""
    corpus_dir.mkdir(parents=True, exist_ok=True)
    fixtures: dict[str, tuple[bytes, str | None]] = {}

    # 1. Digital PDFs
    en_lines = [
        "Quarterly Operations Report 2026",
        "Document ID: OPS-2026-1206-EN",
        "Prepared on December 6, 2026 for PT Sinergi Abadi Sentosa.",
        "Total Processed Invoices: 14,820 units across 3 regional hubs.",
        "Total Approved Amount: USD 248,950.75 payable within 30 days.",
    ]
    id_lines = [
        "SURAT KETERANGAN PENGIRIMAN BARANG",
        "Nomor Dokumen: SKP/2026/XII/0042",
        "Tanggal Terbit: 06 Desember 2026 di Jakarta Selatan.",
        "Jumlah Paket Terverifikasi: 1.250 karton dalam kondisi baik.",
        "Total Nilai Tagihan: Rp 12.500.000 belum termasuk pajak.",
    ]
    bi_lines = [
        "BILINGUAL INVOICE / FAKTUR PENJUALAN",
        "Invoice Number / Nomor Faktur: INV-2026-0881",
        "Date / Tanggal: 2026-12-06",
        "Customer / Pelanggan: PT Nusantara Logistik Mandiri",
        "Amount Due / Total Tagihan: IDR 8,750,000",
    ]
    fixtures["digital_en.pdf"] = (build_pdf([PdfPageSpec(text=en_lines)]), "\n".join(en_lines))
    fixtures["digital_id.pdf"] = (build_pdf([PdfPageSpec(text=id_lines)]), "\n".join(id_lines))
    fixtures["digital_bilingual.pdf"] = (build_pdf([PdfPageSpec(text=bi_lines)]), "\n".join(bi_lines))

    # 2. Scanned PDFs
    scan_en_lines = [
        "SCANNED DELIVERY RECEIPT",
        "Reference: SDR-2026-4410",
        "Warehouse Alpha confirmed 320 units received.",
        "Total Weight: 1,450 kilograms on 2026-12-06.",
    ]
    scan_id_lines = [
        "BUKTI PEMBAYARAN RESMI",
        "Nomor Transaksi: BPR-2026-7712",
        "Pembayaran diterima sejumlah Rp 4.500.000",
        "Tanggal transaksi 06 Desember 2026 Jakarta",
    ]
    scan_en_img = render_text_image(scan_en_lines)
    scan_id_img = render_text_image(scan_id_lines)
    scan_low_img = make_low_contrast(scan_en_img)
    fixtures["scanned_en.pdf"] = (build_pdf([PdfPageSpec(image=scan_en_img)]), "\n".join(scan_en_lines))
    fixtures["scanned_id.pdf"] = (build_pdf([PdfPageSpec(image=scan_id_img)]), "\n".join(scan_id_lines))
    fixtures["scanned_low_contrast.pdf"] = (build_pdf([PdfPageSpec(image=scan_low_img)]), "\n".join(scan_en_lines))

    # 3. Mixed-content PDFs
    mixed_p1 = [
        "Page One Native Digital Header",
        "Contract Reference: MIX-2026-001",
        "All clauses below are stored as vector text.",
    ]
    mixed_p2_lines = [
        "PAGE TWO SCANNED ATTACHMENT",
        "Verification Code: SCN-9921",
        "Stamped and archived by operations desk.",
    ]
    mixed_p3_img_lines = [
        "PAGE THREE EMBEDDED SCAN BODY",
        "Approval Number: APR-5580",
        "Sparse header plus scanned document block.",
    ]
    fixtures["mixed_3page.pdf"] = (
        build_pdf([
            PdfPageSpec(text=mixed_p1),
            PdfPageSpec(image=render_text_image(mixed_p2_lines)),
            PdfPageSpec(
                text=["Page 3"],  # < 20 visible chars -> sparse text + embedded scanned image
                image=render_text_image(mixed_p3_img_lines, size=(1400, 700)),
                image_box=(40, 120, 530, 500),
                text_origin=(72, 740),
            ),
        ]),
        None,
    )
    hybrid_native = [
        "Hybrid Page Native Header Summary",
        "Document Reference: HYB-2026-0301",
        "This top section contains over sixty characters of native PDF text.",
    ]
    hybrid_img_lines = [
        "EMBEDDED IMAGE TABLE BLOCK",
        "Serial Number: IMG-7741",
        "Net Weight: 880 kg",
    ]
    fixtures["mixed_hybrid_page.pdf"] = (
        build_pdf([
            PdfPageSpec(
                text=hybrid_native,
                image=render_text_image(hybrid_img_lines, size=(1200, 600)),
                image_box=(50, 100, 500, 420),
                text_origin=(72, 740),
            )
        ]),
        None,
    )

    # 4. Multipage PDFs (5 pages)
    mp_digital_pages = [
        PdfPageSpec(text=[
            f"MULTIPAGE DIGITAL SECTION {i}",
            f"Marker Token: PAGE_MARKER_{i}_OF_5",
            f"Record index {1000 + i} verified on 2026-12-0{i}.",
        ])
        for i in range(1, 6)
    ]
    fixtures["multipage_5p_digital.pdf"] = (build_pdf(mp_digital_pages), None)

    mp_mixed_pages = [
        PdfPageSpec(text=["MIXED PAGE 1 DIGITAL", "Token: MIXED_PAGE_ONE_DIGITAL_LAYER"]),
        PdfPageSpec(image=render_text_image(["MIXED PAGE 2 SCANNED", "Token: MIXED_PAGE_TWO_SCAN"])),
        PdfPageSpec(text=["MIXED PAGE 3 DIGITAL", "Token: MIXED_PAGE_THREE_DIGITAL_LAYER"]),
        PdfPageSpec(image=render_text_image(["MIXED PAGE 4 SCANNED", "Token: MIXED_PAGE_FOUR_SCAN"])),
        PdfPageSpec(text=["MIXED PAGE 5 DIGITAL", "Token: MIXED_PAGE_FIVE_DIGITAL_LAYER"]),
    ]
    fixtures["multipage_5p_mixed.pdf"] = (build_pdf(mp_mixed_pages), None)

    # Slow 5-page scanned PDF for cancellation & timeout lifecycle checks
    slow_pages = [
        PdfPageSpec(
            image=render_text_image(
                [
                    f"LIFECYCLE STRESS PAGE {i} OF 5",
                    f"Transaction Batch Reference: LIFE-2026-00{i}",
                    "PT Sinergi Abadi Sentosa Logistics Audit Record",
                    "Verified quantity 950 units at Jakarta Depot",
                    "Status active pending automated archival check",
                    "Additional verification line for OCR workload",
                ],
                size=(1600, 1100),
            )
        )
        for i in range(1, 6)
    ]
    fixtures["lifecycle_5p_scanned.pdf"] = (build_pdf(slow_pages), None)

    # 6. Rotated PDFs
    rot_lines = [
        "ROTATED DOCUMENT VERIFICATION",
        "Tracking Code: ROT-2026-9018",
        "PT Sinergi Abadi Sentosa Archive",
        "Date: December 6, 2026",
    ]
    fixtures["pdf_rotate_90_digital.pdf"] = (build_pdf([PdfPageSpec(text=rot_lines, rotate=90)]), "\n".join(rot_lines))
    fixtures["pdf_rotate_180_digital.pdf"] = (build_pdf([PdfPageSpec(text=rot_lines, rotate=180)]), "\n".join(rot_lines))
    fixtures["pdf_rotate_270_digital.pdf"] = (build_pdf([PdfPageSpec(text=rot_lines, rotate=270)]), "\n".join(rot_lines))

    rot_scan_img = render_text_image(rot_lines, size=(1200, 1200))
    fixtures["pdf_rotate_90_scanned.pdf"] = (build_pdf([PdfPageSpec(image=rot_scan_img, rotate=90)]), "\n".join(rot_lines))

    # Sideways rasterized text inside /Rotate 0 PDF (needs OSD auto-rotate to read upright)
    sideways_lines = [
        "SIDEWAYS SCANNED DOCUMENT PAGE",
        "Invoice Number: SDW-2026-8844",
        "Customer: PT Sinergi Abadi Sentosa",
        "Amount: IDR 15,000,000",
        "Approved by Operations Manager",
        "Jakarta December 2026",
    ]
    upright_img = render_text_image(sideways_lines, size=(1400, 1000))
    # Rotate 90 CCW so 90 CW brings it upright
    sideways_90_img = rotate_image_ccw(upright_img, 90)
    sideways_180_img = rotate_image_ccw(upright_img, 180)
    fixtures["pdf_sideways_raster_90.pdf"] = (build_pdf([PdfPageSpec(image=sideways_90_img, rotate=0)]), "\n".join(sideways_lines))
    fixtures["pdf_sideways_raster_180.pdf"] = (build_pdf([PdfPageSpec(image=sideways_180_img, rotate=0)]), "\n".join(sideways_lines))

    # 7. Password-protected PDF
    fixtures["password_protected.pdf"] = (PASSWORD_PROTECTED_PDF, None)

    # 8. Blank pages
    fixtures["blank_page.pdf"] = (build_pdf([PdfPageSpec(text=[])]), "")
    blank_arr = np.full((600, 800), 255, dtype=np.uint8)
    fixtures["blank_white.png"] = (encode_image(blank_arr, "PNG"), "")

    # 9. Corrupted PDFs & PNG
    fixtures["corrupt_truncated.pdf"] = (b"%PDF-1.4\n1 0 obj\n<< /Type /Catalog /Pages ", None)
    rng = np.random.default_rng(20261206)
    fixtures["corrupt_garbage.pdf"] = (b"%PDF-1.4\n" + rng.bytes(4096), None)
    fixtures["corrupt_empty.pdf"] = (b"", None)
    fixtures["corrupt_truncated.png"] = (b"\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x01\x00garbage", None)

    # 11. Oversized files (MAX_UPLOAD_BYTES = 524,288; Go MaxRequestBytes = 524,288 + 32,768 + 65,536 = 622,592)
    # One just over MaxUploadBytes (550 KiB) and one over MaxRequestBytes (700 KiB)
    base_pdf = fixtures["digital_en.pdf"][0]
    pad_550k = b"%" + (b"A" * (550_000 - len(base_pdf) - 2)) + b"\n"
    fixtures["oversized_550k.pdf"] = (base_pdf + pad_550k, None)
    pad_700k = b"%" + (b"B" * (700_000 - len(base_pdf) - 2)) + b"\n"
    fixtures["oversized_700k.pdf"] = (base_pdf + pad_700k, None)
    # Oversized PNG (~680 KiB via random noise)
    noise_arr = rng.integers(0, 256, size=(900, 800), dtype=np.uint8)
    fixtures["oversized_noise.png"] = (encode_image(noise_arr, "PNG"), None)

    # 12. Excessive page count (8 pages > MAX_PDF_PAGES=6)
    eight_pages = [
        PdfPageSpec(text=[f"EXCESSIVE PAGE {i} OF 8", f"Token: PAGE_EIGHT_DOC_{i}"])
        for i in range(1, 9)
    ]
    fixtures["excessive_8pages.pdf"] = (build_pdf(eight_pages), None)

    # 13. PNG fixtures
    png_en_lines = [
        "ENGLISH PNG TEST DOCUMENT",
        "Order Reference: ORD-2026-3102",
        "Total Payable: USD 1,920.50",
    ]
    png_id_lines = [
        "DOKUMEN PENGUJIAN BAHASA INDONESIA",
        "Nomor Surat: SRT-2026-8810",
        "Jumlah Tagihan: Rp 3.750.000",
    ]
    png_bi_lines = [
        "BILINGUAL RECEIPT / KWITANSI RESMI",
        "Reference / Nomor: KWT-2026-5501",
        "Payment Confirmed / Pembayaran Lunas",
    ]
    fixtures["png_en.png"] = (encode_image(render_text_image(png_en_lines), "PNG"), "\n".join(png_en_lines))
    fixtures["png_id.png"] = (encode_image(render_text_image(png_id_lines), "PNG"), "\n".join(png_id_lines))
    fixtures["png_bilingual.png"] = (encode_image(render_text_image(png_bi_lines), "PNG"), "\n".join(png_bi_lines))
    fixtures["png_rgba_transparent.png"] = (make_rgba_transparent_png(png_en_lines), "\n".join(png_en_lines))
    fixtures["png_sideways_90.png"] = (encode_image(sideways_90_img, "PNG"), "\n".join(sideways_lines))

    # 14. JPEG & other image formats
    sample_img = render_text_image(png_en_lines)
    fixtures["sample.jpg"] = (encode_image(sample_img, "JPEG", mode="RGB"), None)
    fixtures["sample.webp"] = (encode_image(sample_img, "WEBP", mode="RGB"), None)
    fixtures["sample.bmp"] = (encode_image(sample_img, "BMP", mode="RGB"), None)
    fixtures["sample.tiff"] = (encode_image(sample_img, "TIFF", mode="RGB"), None)
    fixtures["sample.txt"] = (b"Plain text document that is neither PNG nor PDF.\n", None)

    # 17. Branches the first fifteen categories do not reach
    tilt_lines = [
        "SLIGHTLY TILTED SCAN RECORD",
        "Reference Number: TLT-2026-1177",
        "Received by warehouse Bekasi on 06 December 2026",
        "Total 480 cartons in good condition",
        "Signature of the receiving officer",
    ]
    tilt_src = render_text_image(tilt_lines)
    for degrees in (-7, -3, 2, 5, 11):
        name = f"tilt_{degrees:+d}.png"
        fixtures[name] = (encode_image(rotate_image_ccw(tilt_src, degrees), "PNG"), None)
    fixtures["tilt_pdf_4.pdf"] = (build_pdf([PdfPageSpec(image=rotate_image_ccw(tilt_src, 4))]), None)
    fixtures["tilt_sideways_93.png"] = (encode_image(rotate_image_ccw(tilt_src, 93), "PNG"), None)

    table = Image.new("L", (1400, 700), 255)
    draw = ImageDraw.Draw(table)
    cell_font = ImageFont.load_default(size=36)
    rows = [("Item", "Qty", "Price"), ("Pallet", "12", "1.500.000"), ("Crate", "7", "820.000"), ("Drum", "31", "2.115.500")]
    for r, row in enumerate(rows):
        for c, cell in enumerate(row):
            x, y = 60 + c * 420, 60 + r * 110
            draw.rectangle((x, y, x + 420, y + 110), outline=0, width=3)
            draw.text((x + 30, y + 30), cell, fill=0, font=cell_font)
    fixtures["table.png"] = (encode_image(np.asarray(table), "PNG"), None)
    fixtures["table.pdf"] = (build_pdf([PdfPageSpec(image=np.asarray(table), image_box=(30, 300, 550, 275))]), None)

    gray16 = Image.fromarray(render_text_image(png_en_lines).astype(np.uint16) * 257)
    buf = io.BytesIO(); gray16.save(buf, format="PNG"); fixtures["png_gray16.png"] = (buf.getvalue(), None)
    for mode in ("P", "1", "LA", "RGB"):
        fixtures[f"png_mode_{mode}.png"] = (encode_image(render_text_image(png_en_lines), "PNG", mode=mode), None)
    fixtures["png_tiny.png"] = (encode_image(render_text_image(["Tiny 42"], size=(180, 50), font_px=22, margin=10), "PNG"), None)

    # What a text layer may claim: astral characters, lone surrogates, NUL, separators, ligatures.
    claims = {
        ord("a"): "\U0001F600", ord("b"): "\ud800", ord("c"): "\x00", ord("d"): "\u00a0", ord("e"): "\u00ad",
        ord("f"): "\ufb01", ord("g"): "\x1c", ord("h"): "\u200b", ord("i"): "\u2028", ord("j"): "\udc00",
        ord("k"): "<>&\"", ord("l"): "\u0301", ord("m"): "\ue000", ord("n"): "\ufffd", ord("o"): "\U000E0001",
    }
    odd = [f"START {c} END WORDS FOR LENGTH" for c in "abcdefghijklmno"]
    fixtures["text_layer_odd.pdf"] = (build_pdf([PdfPageSpec(text=odd, to_unicode=claims)]), None)
    fixtures["text_layer_markup.pdf"] = (build_pdf([PdfPageSpec(text=["<script>alert(1)</script> & \"quoted\" \\ back"])]), None)

    covered = render_text_image(["STAMP INSIDE FORM OBJECT", "Code: FRM-5521"], size=(1200, 500))
    native_head = ["Native text above a picture held in a form object", "Reference FORM-2026-0001 verified today"]
    fixtures["form_xobject_image.pdf"] = (
        build_pdf([PdfPageSpec(text=native_head, image=covered, image_box=(50, 100, 500, 300), form_image=True, text_origin=(72, 740))]), None)
    fixtures["text_over_image.pdf"] = (
        build_pdf([PdfPageSpec(text=["Invisible overlay words repeat the scan", "Reference OVL-2026-0009 total 950"],
                               image=render_text_image(["Background picture words here", "Second picture line 12345"]),
                               text_origin=(72, 600))]), None)
    fixtures["annotation_stamp.pdf"] = (build_pdf([PdfPageSpec(annotation="APPROVED STAMP 2026 JAKARTA")]), None)
    fixtures["cropped.pdf"] = (
        build_pdf([PdfPageSpec(text=rot_lines, crop=(36, 400, 500, 760))]), None)
    fixtures["cropped_rotated.pdf"] = (
        build_pdf([PdfPageSpec(text=rot_lines, crop=(36, 400, 500, 760), rotate=270)]), None)
    fixtures["page_large.pdf"] = (
        build_pdf([PdfPageSpec(text=["Large sheet"], media=(1400, 1400), text_origin=(100, 1300), font_size=40)]), None)
    fixtures["page_huge.pdf"] = (build_pdf([PdfPageSpec(media=(200000, 200000))]), None)
    fixtures["page_zero.pdf"] = (build_pdf([PdfPageSpec(media=(0, 0))]), None)
    fixtures["page_no_pages.pdf"] = (build_pdf([]), None)

    manifest: dict[str, dict[str, Any]] = {}
    for name, (data, gt) in sorted(fixtures.items()):
        path = corpus_dir / name
        path.write_bytes(data)
        manifest[name] = {
            "path": str(path),
            "bytes": len(data),
            "sha256": hashlib.sha256(data).hexdigest(),
            "ground_truth": gt,
        }
    (corpus_dir / "manifest.json").write_text(json.dumps(manifest, indent=2) + "\n")
    return manifest


# ---------------------------------------------------------------------------
# Text comparison & similarity metrics
# ---------------------------------------------------------------------------

def normalize_text(s: str) -> str:
    return re.sub(r"\s+", " ", s.replace("\r\n", "\n").replace("\r", "\n")).strip()


def levenshtein(a: str, b: str) -> int:
    if a == b:
        return 0
    if not a:
        return len(b)
    if not b:
        return len(a)
    if len(a) < len(b):
        a, b = b, a
    prev = list(range(len(b) + 1))
    for i, ca in enumerate(a, start=1):
        curr = [i]
        for j, cb in enumerate(b, start=1):
            cost = 0 if ca == cb else 1
            curr.append(min(prev[j] + 1, curr[j - 1] + 1, prev[j - 1] + cost))
        prev = curr
    return prev[-1]


def cer(ref: str, hyp: str) -> float:
    rn = normalize_text(ref)
    hn = normalize_text(hyp)
    if not rn and not hn:
        return 0.0
    if not rn:
        return 1.0
    return round(levenshtein(rn, hn) / len(rn), 4)


# ---------------------------------------------------------------------------
# Server management
# ---------------------------------------------------------------------------

def pick_free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        return int(s.getsockname()[1])


def wait_ready(url: str, timeout: float = 30.0, any_status: bool = False) -> None:
    deadline = time.monotonic() + timeout
    last_err = None
    while time.monotonic() < deadline:
        try:
            r = httpx.get(f"{url}/api/v1/ocr/ready", timeout=2.0)
            if r.status_code == 200 or any_status:
                return
            last_err = f"status={r.status_code} body={r.text[:200]}"
        except Exception as exc:
            last_err = str(exc)
        time.sleep(0.25)
    raise RuntimeError(f"Server at {url} did not become ready within {timeout}s ({last_err})")


class ManagedServer:
    def __init__(self, name: str, cmd: list[str], env: dict[str, str], cwd: Path, port: int, log_path: Path):
        self.name = name
        self.cmd = cmd
        self.env = env
        self.cwd = cwd
        self.port = port
        self.url = f"http://127.0.0.1:{port}"
        self.log_path = log_path
        self.proc: subprocess.Popen[bytes] | None = None
        self._log_file = None

    def start(self, any_status: bool = False) -> None:
        self._log_file = open(self.log_path, "wb")
        self.proc = subprocess.Popen(
            self.cmd,
            cwd=str(self.cwd),
            env=self.env,
            stdout=self._log_file,
            stderr=subprocess.STDOUT,
            start_new_session=True,
        )
        try:
            wait_ready(self.url, timeout=30.0, any_status=any_status)
        except Exception:
            self.stop()
            log_tail = self.log_path.read_text(errors="replace")[-1500:]
            raise RuntimeError(f"{self.name} failed to start:\n{log_tail}")

    def stop(self) -> None:
        if self.proc is not None and self.proc.poll() is None:
            try:
                os.killpg(os.getpgid(self.proc.pid), signal.SIGTERM)
                self.proc.wait(timeout=8)
            except Exception:
                try:
                    os.killpg(os.getpgid(self.proc.pid), signal.SIGKILL)
                    self.proc.wait(timeout=3)
                except Exception:
                    pass
        if self._log_file is not None:
            self._log_file.close()
            self._log_file = None


def common_ocr_env(temp_dir: Path, deadline_seconds: float = 90.0) -> dict[str, str]:
    env = os.environ.copy()
    env.update({
        "FSA_RUNTIME_ROLE": "ocr",
        "FSA_OCR_ENABLED": "true",
        "FSA_API_KEYS": API_KEY,
        "FSA_RATE_LIMIT_PER_MINUTE": "0",
        "FSA_OCR_TESSERACT_BINARY": str(TESSERACT_BIN),
        "FSA_OCR_TESSDATA_DIR": str(TESSDATA_DIR),
        "FSA_OCR_MAX_UPLOAD_BYTES": str(MAX_UPLOAD_BYTES),
        "FSA_OCR_MAX_PDF_PAGES": str(MAX_PDF_PAGES),
        "FSA_OCR_PROCESSING_DEADLINE_SECONDS": str(deadline_seconds),
        "FSA_OCR_TEMP_DIR": str(temp_dir),
        "FSA_OCR_MAX_CONCURRENT": "2",
        "FSA_OCR_MAX_QUEUED": "6",
        "FSA_OCR_AUTO_ROTATE": "true",
        "FSA_OCR_PDF_ISOLATION": "process",
    })
    return env


def start_py_server(temp_dir: Path, run_dir: Path, deadline_seconds: float = 90.0, profile: str = "") -> ManagedServer:
    port = pick_free_port()
    env = common_ocr_env(temp_dir, deadline_seconds=deadline_seconds)
    env.update(PROFILES[profile])
    cmd = [
        str(PY_BIN),
        "-m",
        "uvicorn",
        "--app-dir",
        str(PY_REPO),
        "app.main:app",
        "--host",
        "127.0.0.1",
        "--port",
        str(port),
    ]
    srv = ManagedServer("python-ocr", cmd, env, run_dir, port, run_dir / f"py-{port}.log")
    srv.start(any_status=profile == "disabled")
    return srv


def start_go_server(temp_dir: Path, run_dir: Path, deadline_seconds: float = 90.0, profile: str = "") -> ManagedServer:
    port = pick_free_port()
    env = common_ocr_env(temp_dir, deadline_seconds=deadline_seconds)
    env["FSA_LISTEN_ADDR"] = f"127.0.0.1:{port}"
    env["FSA_OCR_PDF_WORKER_COMMAND"] = str(PDFIUM_WORKER)
    env.update(PROFILES[profile])
    cmd = [str(GO_BIN), "--role", "ocr"]
    srv = ManagedServer("go-ocr", cmd, env, REPO_ROOT, port, run_dir / f"go-{port}.log")
    srv.start(any_status=profile == "disabled")
    return srv


# ---------------------------------------------------------------------------
# Process inspection helpers (macOS ps)
# ---------------------------------------------------------------------------

def list_descendant_workers(parent_pid: int) -> list[dict[str, Any]]:
    """Return any running/zombie fsa-pdfium-worker or tesseract processes (all & children of parent_pid)."""
    out = subprocess.check_output(["ps", "-axo", "pid=,ppid=,stat=,comm=,args="], text=True)
    matches = []
    for line in out.splitlines():
        parts = line.strip().split(None, 4)
        if len(parts) < 4:
            continue
        pid, ppid, stat, comm = int(parts[0]), int(parts[1]), parts[2], parts[3]
        args = parts[4] if len(parts) > 4 else comm
        low = args.lower()
        if "fsa-pdfium-worker" in low or os.path.basename(comm).lower() == "tesseract" or " tesseract " in low:
            if ppid == parent_pid or "fsa-pdfium-worker" in low or "fsa-ocr-" in low:
                matches.append({"pid": pid, "ppid": ppid, "stat": stat, "comm": comm, "args": args})
    return matches


def list_temp_entries(temp_dir: Path) -> list[str]:
    if not temp_dir.exists():
        return []
    return sorted(str(p.relative_to(temp_dir)) for p in temp_dir.rglob("*"))


# ---------------------------------------------------------------------------
# Differential case definitions (all 15 categories)
# ---------------------------------------------------------------------------

@dataclass
class DiffCase:
    name: str
    category: str
    fixture: str | None = None
    method: str = "POST"
    path: str = "/api/v1/ocr/extract"
    content_type: str = "application/octet-stream"
    filename: str | None = None
    form: dict[str, str] = field(default_factory=dict)
    headers: dict[str, str] = field(default_factory=dict)
    profile: str = ""     # which server settings (PROFILES) answer it
    chunked: bool = False  # the body does not say how long it is


#: Settings applied to both servers alike, to reach the refusals the default limits never do.
PROFILES: dict[str, dict[str, str]] = {
    "": {},
    "pixels": {"FSA_OCR_MAX_IMAGE_PIXELS": "1000000", "FSA_OCR_MAX_RENDERED_PAGE_PIXELS": "4000000",
               "FSA_OCR_MAX_CUMULATIVE_RENDERED_PIXELS": "9000000"},
    "min_dpi": {"FSA_OCR_MAX_RENDERED_PAGE_PIXELS": "4000000", "FSA_OCR_MIN_RENDER_DPI": "100"},
    "budget": {"FSA_OCR_MAX_OCR_PAGES": "1", "FSA_OCR_MAX_RESPONSE_BYTES": "700"},
    "no_rotate": {"FSA_OCR_AUTO_ROTATE": "false", "FSA_OCR_NATIVE_MIN_CHARS": "1000"},
    "cumulative": {"FSA_OCR_MAX_CUMULATIVE_RENDERED_PIXELS": "10000000"},
    "disabled": {"FSA_OCR_ENABLED": "false"},
}


def extra_cases() -> list[DiffCase]:
    out: list[DiffCase] = []

    def add(name: str, fixture: str, profile: str = "", form: dict[str, str] | None = None,
            headers: dict[str, str] | None = None, chunked: bool = False) -> None:
        ctype = "application/pdf" if fixture.endswith(".pdf") else "image/png"
        out.append(DiffCase(name, "17_branches", fixture, content_type=ctype, profile=profile,
                            form={"languages": "eng", **(form or {})}, headers=headers or {}, chunked=chunked))

    for name in ("tilt_-7.png", "tilt_-3.png", "tilt_+2.png", "tilt_+5.png", "tilt_+11.png", "tilt_pdf_4.pdf",
                 "tilt_sideways_93.png", "table.png", "table.pdf", "png_gray16.png", "png_mode_P.png",
                 "png_mode_1.png", "png_mode_LA.png", "png_mode_RGB.png", "png_tiny.png", "text_layer_odd.pdf",
                 "text_layer_markup.pdf", "form_xobject_image.pdf", "text_over_image.pdf", "annotation_stamp.pdf",
                 "cropped.pdf", "cropped_rotated.pdf", "page_large.pdf", "page_huge.pdf", "page_zero.pdf",
                 "page_no_pages.pdf"):
        add(f"branch_{name}", name, form={"detail": "word"})
    add("branch_cropped_rotated_ocr", "cropped_rotated.pdf", form={"mode": "ocr"})
    add("branch_annotation_native", "annotation_stamp.pdf", form={"mode": "native"})
    add("limit_image_pixels", "png_en.png", "pixels")
    add("limit_rendered_pixels", "scanned_en.pdf", "pixels")
    add("limit_hybrid_not_attempted", "mixed_hybrid_page.pdf", "pixels")
    add("limit_downscaled_dpi", "scanned_en.pdf", "min_dpi")
    add("limit_downscaled_hybrid", "mixed_hybrid_page.pdf", "min_dpi")
    add("limit_just_above_min_dpi", "page_large.pdf", "min_dpi", form={"mode": "ocr"})
    add("limit_below_min_dpi", "page_huge.pdf", "min_dpi", form={"mode": "ocr"})
    add("limit_cumulative_pixels", "mixed_3page.pdf", "cumulative", form={"mode": "ocr"})
    add("limit_ocr_pages_up_front", "mixed_3page.pdf", "budget", form={"mode": "ocr"})
    add("limit_ocr_pages_reached", "mixed_3page.pdf", "budget")
    add("limit_response_bytes", "multipage_5p_digital.pdf", "budget")
    add("norotate_sideways", "png_sideways_90.png", "no_rotate")
    add("sparse_warning", "digital_en.pdf", "no_rotate")
    add("disabled_extract", "png_en.png", "disabled")
    add("disabled_wrong_key", "png_en.png", "disabled", headers={"X-API-Key": "wrong"})
    out.append(DiffCase("disabled_ready", "17_branches", None, method="GET", path="/api/v1/ocr/ready", profile="disabled"))
    add("auth_wrong_key", "png_en.png", headers={"X-API-Key": "wrong"})
    add("auth_wrong_key_bad_form", "png_en.png", form={"detail": "x"}, headers={"X-API-Key": "wrong"})
    add("auth_wrong_key_oversized", "oversized_700k.pdf", headers={"X-API-Key": "wrong"})
    add("chunked_upload_over_limit", "oversized_550k.pdf", chunked=True)
    add("chunked_request_over_limit", "oversized_700k.pdf", chunked=True)
    add("chunked_ok", "digital_en.pdf", chunked=True)
    return out


def build_cases() -> list[DiffCase]:
    return extra_cases() + [
        # Cat 1: Digital PDF
        DiffCase("digital_en_multiparagraph", "1_digital_pdf", "digital_en.pdf", content_type="application/pdf", form={"languages": "eng"}),
        DiffCase("digital_id_multiparagraph", "1_digital_pdf", "digital_id.pdf", content_type="application/pdf", form={"languages": "ind"}),
        DiffCase("digital_bilingual_word_detail", "1_digital_pdf", "digital_bilingual.pdf", content_type="application/pdf", form={"languages": "ind,eng", "detail": "word"}),
        DiffCase("digital_en_page_detail", "1_digital_pdf", "digital_en.pdf", content_type="application/pdf", form={"languages": "eng", "detail": "page"}),

        # Cat 2: Scanned PDF
        DiffCase("scanned_en_mode_auto", "2_scanned_pdf", "scanned_en.pdf", content_type="application/pdf", form={"mode": "auto", "languages": "eng"}),
        DiffCase("scanned_en_mode_ocr_word", "2_scanned_pdf", "scanned_en.pdf", content_type="application/pdf", form={"mode": "ocr", "languages": "eng", "detail": "word"}),
        DiffCase("scanned_en_mode_native", "2_scanned_pdf", "scanned_en.pdf", content_type="application/pdf", form={"mode": "native", "languages": "eng"}),
        DiffCase("scanned_id_mode_auto", "2_scanned_pdf", "scanned_id.pdf", content_type="application/pdf", form={"mode": "auto", "languages": "ind"}),
        DiffCase("scanned_low_contrast_auto", "2_scanned_pdf", "scanned_low_contrast.pdf", content_type="application/pdf", form={"mode": "auto", "languages": "eng"}),

        # Cat 3: Mixed-content PDF
        DiffCase("mixed_3page_auto", "3_mixed_pdf", "mixed_3page.pdf", content_type="application/pdf", form={"mode": "auto", "languages": "eng"}),
        DiffCase("mixed_3page_ocr", "3_mixed_pdf", "mixed_3page.pdf", content_type="application/pdf", form={"mode": "ocr", "languages": "eng"}),
        DiffCase("mixed_3page_native", "3_mixed_pdf", "mixed_3page.pdf", content_type="application/pdf", form={"mode": "native", "languages": "eng"}),
        DiffCase("mixed_hybrid_page_auto", "3_mixed_pdf", "mixed_hybrid_page.pdf", content_type="application/pdf", form={"mode": "auto", "languages": "eng"}),

        # Cat 4: Multipage PDF (5 pages)
        DiffCase("multipage_5p_digital", "4_multipage_pdf", "multipage_5p_digital.pdf", content_type="application/pdf", form={"mode": "auto", "languages": "eng"}),
        DiffCase("multipage_5p_mixed", "4_multipage_pdf", "multipage_5p_mixed.pdf", content_type="application/pdf", form={"mode": "auto", "languages": "eng"}),

        # Cat 5: PDF page range
        DiffCase("pagerange_2_to_4", "5_pdf_page_range", "multipage_5p_digital.pdf", content_type="application/pdf", form={"page_from": "2", "page_to": "4", "languages": "eng"}),
        DiffCase("pagerange_from_3", "5_pdf_page_range", "multipage_5p_digital.pdf", content_type="application/pdf", form={"page_from": "3", "languages": "eng"}),
        DiffCase("pagerange_to_2", "5_pdf_page_range", "multipage_5p_digital.pdf", content_type="application/pdf", form={"page_to": "2", "languages": "eng"}),
        DiffCase("pagerange_single_2_2", "5_pdf_page_range", "multipage_5p_mixed.pdf", content_type="application/pdf", form={"page_from": "2", "page_to": "2", "languages": "eng"}),

        # Cat 6: PDF with rotation
        DiffCase("pdf_rotate_90_digital", "6_pdf_rotation", "pdf_rotate_90_digital.pdf", content_type="application/pdf", form={"languages": "eng"}),
        DiffCase("pdf_rotate_180_digital", "6_pdf_rotation", "pdf_rotate_180_digital.pdf", content_type="application/pdf", form={"languages": "eng"}),
        DiffCase("pdf_rotate_270_digital", "6_pdf_rotation", "pdf_rotate_270_digital.pdf", content_type="application/pdf", form={"languages": "eng"}),
        DiffCase("pdf_rotate_90_scanned", "6_pdf_rotation", "pdf_rotate_90_scanned.pdf", content_type="application/pdf", form={"mode": "auto", "languages": "eng"}),
        DiffCase("pdf_sideways_raster_90", "6_pdf_rotation", "pdf_sideways_raster_90.pdf", content_type="application/pdf", form={"mode": "auto", "languages": "eng"}),
        DiffCase("pdf_sideways_raster_180", "6_pdf_rotation", "pdf_sideways_raster_180.pdf", content_type="application/pdf", form={"mode": "auto", "languages": "eng"}),

        # Cat 7: Password-protected PDF
        DiffCase("pdf_password_protected", "7_password_pdf", "password_protected.pdf", content_type="application/pdf"),

        # Cat 8: Blank page
        DiffCase("blank_pdf_auto", "8_blank_page", "blank_page.pdf", content_type="application/pdf", form={"mode": "auto"}),
        DiffCase("blank_pdf_native", "8_blank_page", "blank_page.pdf", content_type="application/pdf", form={"mode": "native"}),
        DiffCase("blank_png", "8_blank_page", "blank_white.png", content_type="image/png"),

        # Cat 9: Corrupted PDF / PNG / empty
        DiffCase("corrupt_pdf_truncated", "9_corrupted_pdf", "corrupt_truncated.pdf", content_type="application/pdf"),
        DiffCase("corrupt_pdf_garbage", "9_corrupted_pdf", "corrupt_garbage.pdf", content_type="application/pdf"),
        DiffCase("corrupt_empty_0byte", "9_corrupted_pdf", "corrupt_empty.pdf", content_type="application/pdf"),
        DiffCase("corrupt_png_truncated", "9_corrupted_pdf", "corrupt_truncated.png", content_type="image/png"),

        # Cat 10: Invalid page range
        DiffCase("invalid_pr_from_0", "10_invalid_page_range", "multipage_5p_digital.pdf", content_type="application/pdf", form={"page_from": "0"}),
        DiffCase("invalid_pr_from_gt_to", "10_invalid_page_range", "multipage_5p_digital.pdf", content_type="application/pdf", form={"page_from": "5", "page_to": "2"}),
        DiffCase("invalid_pr_out_of_bounds", "10_invalid_page_range", "multipage_5p_digital.pdf", content_type="application/pdf", form={"page_from": "99"}),
        DiffCase("invalid_pr_non_numeric", "10_invalid_page_range", "multipage_5p_digital.pdf", content_type="application/pdf", form={"page_from": "abc"}),
        DiffCase("invalid_pr_on_png_2", "10_invalid_page_range", "png_en.png", content_type="image/png", form={"page_from": "2"}),
        DiffCase("invalid_pr_on_png_1_1", "10_invalid_page_range", "png_en.png", content_type="image/png", form={"page_from": "1", "page_to": "1"}),

        # Cat 11: Oversized file
        DiffCase("oversized_pdf_550k", "11_oversized_file", "oversized_550k.pdf", content_type="application/pdf"),
        DiffCase("oversized_pdf_700k", "11_oversized_file", "oversized_700k.pdf", content_type="application/pdf"),
        DiffCase("oversized_png_noise", "11_oversized_file", "oversized_noise.png", content_type="image/png"),

        # Cat 12: Excessive page count
        DiffCase("excessive_pages_full", "12_excessive_pages", "excessive_8pages.pdf", content_type="application/pdf"),
        DiffCase("excessive_pages_sliced_1_3", "12_excessive_pages", "excessive_8pages.pdf", content_type="application/pdf", form={"page_from": "1", "page_to": "3"}),

        # Cat 13: PNG
        DiffCase("png_en_detail_line", "13_png", "png_en.png", content_type="image/png", form={"languages": "eng", "detail": "line"}),
        DiffCase("png_id_detail_line", "13_png", "png_id.png", content_type="image/png", form={"languages": "ind", "detail": "line"}),
        DiffCase("png_bilingual_detail_page", "13_png", "png_bilingual.png", content_type="image/png", form={"languages": "ind,eng", "detail": "page"}),
        DiffCase("png_bilingual_detail_word", "13_png", "png_bilingual.png", content_type="image/png", form={"languages": "ind,eng", "detail": "word"}),
        DiffCase("png_rgba_transparent", "13_png", "png_rgba_transparent.png", content_type="image/png", form={"languages": "eng", "detail": "line"}),
        DiffCase("png_sideways_90", "13_png", "png_sideways_90.png", content_type="image/png", form={"languages": "eng", "detail": "line"}),

        # Cat 14: JPEG & other formats
        DiffCase("format_jpeg_typed", "14_jpeg_and_formats", "sample.jpg", content_type="image/jpeg"),
        DiffCase("format_jpeg_octet", "14_jpeg_and_formats", "sample.jpg", content_type="application/octet-stream"),
        DiffCase("format_webp_octet", "14_jpeg_and_formats", "sample.webp", content_type="application/octet-stream"),
        DiffCase("format_bmp_octet", "14_jpeg_and_formats", "sample.bmp", content_type="application/octet-stream"),
        DiffCase("format_tiff_octet", "14_jpeg_and_formats", "sample.tiff", content_type="application/octet-stream"),
        DiffCase("format_plaintext_octet", "14_jpeg_and_formats", "sample.txt", content_type="application/octet-stream"),

        # Cat 15: Additional params & endpoints
        DiffCase("param_lang_disallowed_fra", "15_params_and_meta", "png_en.png", content_type="image/png", form={"languages": "fra"}),
        DiffCase("param_lang_plus_sep", "15_params_and_meta", "png_bilingual.png", content_type="image/png", form={"languages": "ind+eng"}),
        DiffCase("param_detail_invalid", "15_params_and_meta", "png_en.png", content_type="image/png", form={"detail": "paragraph"}),
        DiffCase("param_mode_invalid", "15_params_and_meta", "digital_en.pdf", content_type="application/pdf", form={"mode": "hybrid"}),
        DiffCase("param_png_mode_native", "15_params_and_meta", "png_en.png", content_type="image/png", form={"mode": "native"}),
        DiffCase("param_custom_request_id", "15_params_and_meta", "digital_en.pdf", content_type="application/pdf", form={"languages": "eng"}, headers={"X-Request-ID": "req-ocr-cert-0001"}),
        DiffCase("endpoint_ocr_ready", "15_params_and_meta", None, method="GET", path="/api/v1/ocr/ready"),
        DiffCase('form_unknown_field', "16_form_contract", 'png_en.png', content_type='image/png', form={'colour': 'red'}),
        DiffCase('form_unknown_two_fields', "16_form_contract", 'png_en.png', content_type='image/png', form={'a': '1', 'b': '2'}),
        DiffCase('form_detail_empty', "16_form_contract", 'png_en.png', content_type='image/png', form={'detail': ''}),
        DiffCase('form_mode_empty', "16_form_contract", 'png_en.png', content_type='image/png', form={'mode': ''}),
        DiffCase('form_languages_empty', "16_form_contract", 'png_en.png', content_type='image/png', form={'languages': ''}),
        DiffCase('form_languages_blank', "16_form_contract", 'png_en.png', content_type='image/png', form={'languages': '   '}),
        DiffCase('form_languages_separators_only', "16_form_contract", 'png_en.png', content_type='image/png', form={'languages': ' , + '}),
        DiffCase('form_languages_upper_dup', "16_form_contract", 'png_en.png', content_type='image/png', form={'languages': 'ENG, eng'}),
        DiffCase('form_languages_five', "16_form_contract", 'png_en.png', content_type='image/png', form={'languages': 'aaa,bbb,ccc,ddd,eee'}),
        DiffCase('form_languages_long_unknown', "16_form_contract", 'png_en.png', content_type='image/png', form={'languages': 'abcdefghijklmnopqrstuvwxyz'}),
        DiffCase('form_languages_space_separated', "16_form_contract", 'png_en.png', content_type='image/png', form={'languages': 'ind eng'}),
        DiffCase('form_page_from_float', "16_form_contract", 'png_en.png', content_type='image/png', form={'page_from': '1.5'}),
        DiffCase('form_page_from_float_zero', "16_form_contract", 'png_en.png', content_type='image/png', form={'page_from': '1.0'}),
        DiffCase('form_page_from_spaces', "16_form_contract", 'png_en.png', content_type='image/png', form={'page_from': ' 1 '}),
        DiffCase('form_page_from_empty', "16_form_contract", 'png_en.png', content_type='image/png', form={'page_from': ''}),
        DiffCase('form_page_from_negative', "16_form_contract", 'png_en.png', content_type='image/png', form={'page_from': '-1'}),
        DiffCase('form_page_from_plus', "16_form_contract", 'png_en.png', content_type='image/png', form={'page_from': '+1'}),
        DiffCase('form_page_from_underscore', "16_form_contract", 'png_en.png', content_type='image/png', form={'page_from': '1_0'}),
        DiffCase('form_page_from_huge', "16_form_contract", 'png_en.png', content_type='image/png', form={'page_from': '99999999999999999999'}),
        DiffCase('form_page_to_bool', "16_form_contract", 'png_en.png', content_type='image/png', form={'page_to': 'true'}),
        DiffCase('form_several_errors', "16_form_contract", 'png_en.png', content_type='image/png', form={'detail': 'x', 'mode': 'y', 'page_from': '0', 'page_to': 'z', 'extra': '1'}),
        DiffCase('declared_text_plain', "16_form_contract", 'png_en.png', content_type='text/plain', form={}),
        DiffCase('declared_png_params', "16_form_contract", 'png_en.png', content_type='IMAGE/PNG; charset=binary', form={'languages': 'eng'}),
        DiffCase('declared_pdf_for_png', "16_form_contract", 'png_en.png', content_type='application/pdf', form={'languages': 'eng'}),
        DiffCase('declared_x_pdf', "16_form_contract", 'digital_en.pdf', content_type='application/x-pdf', form={'languages': 'eng'}),
        DiffCase("form_missing_file", "16_form_contract", None, form={"languages": "eng"}),
        DiffCase("form_file_as_text", "16_form_contract", None, form={"file": "hello"}),
    ]


# ---------------------------------------------------------------------------
# Request execution & deep comparison
# ---------------------------------------------------------------------------

def send_case(client: httpx.Client, base_url: str, case: DiffCase, corpus_dir: Path) -> dict[str, Any]:
    headers = {"X-API-Key": API_KEY, **case.headers}
    t0 = time.perf_counter()
    if case.method == "GET":
        resp = client.get(f"{base_url}{case.path}", headers=headers, timeout=60.0)
    else:
        if case.fixture is None:
            # No file part at all: the text fields, still sent as multipart.
            parts = [(k, (None, v)) for k, v in case.form.items()]
            resp = client.post(f"{base_url}{case.path}", headers=headers, files=parts, timeout=60.0)
        else:
            raw = (corpus_dir / case.fixture).read_bytes()
            files = {"file": (case.filename or case.fixture, raw, case.content_type)}
            if case.chunked:
                built = client.build_request("POST", f"{base_url}{case.path}", files=files, data=case.form)
                body = built.read()
                headers = {**headers, "Content-Type": built.headers["content-type"]}
                resp = client.post(
                    f"{base_url}{case.path}", headers=headers, timeout=60.0,
                    content=(body[i:i + 65536] for i in range(0, len(body), 65536)),
                )
            else:
                resp = client.post(f"{base_url}{case.path}", headers=headers, files=files, data=case.form, timeout=60.0)
    elapsed_ms = round((time.perf_counter() - t0) * 1000, 1)
    try:
        body = resp.json()
    except Exception:
        body = {"__raw__": resp.text[:400]}
    return {
        "status": resp.status_code,
        "headers": {k.lower(): v for k, v in resp.headers.items()},
        "body": body,
        "elapsed_ms": elapsed_ms,
    }


def extract_error_info(body: Any) -> dict[str, Any]:
    if not isinstance(body, dict):
        return {"code": None, "message": None, "details": None}
    if "error" in body and isinstance(body["error"], dict):
        err = body["error"]
        return {
            "code": err.get("code"),
            "message": err.get("message"),
            "details": err.get("details"),
        }
    if "detail" in body:
        return {"code": "fastapi_validation", "message": str(body["detail"])[:200], "details": body["detail"]}
    return {"code": None, "message": None, "details": None}


#: The only fields that may differ: a clock, and the id each server makes up for itself.
VOLATILE_META = ("processing_time_ms",)


def deep_diff(a: Any, b: Any, at: str, out: list[str]) -> None:
    """Every difference between two JSON values. Numbers must be equal in value and type."""
    if isinstance(a, dict) and isinstance(b, dict):
        for k in sorted(set(a) | set(b)):
            if k not in a:
                out.append(f"{at}/{k}: key only in go")
            elif k not in b:
                out.append(f"{at}/{k}: key only in py")
            else:
                deep_diff(a[k], b[k], f"{at}/{k}", out)
    elif isinstance(a, list) and isinstance(b, list):
        if len(a) != len(b):
            out.append(f"{at}: length py={len(a)} go={len(b)}")
        for n, (x, y) in enumerate(zip(a, b)):
            deep_diff(x, y, f"{at}[{n}]", out)
    elif type(a) is bool or type(b) is bool or a is None or b is None:
        if a is not b:
            out.append(f"{at}: py={a!r:.80} go={b!r:.80}")
    elif type(a) is not type(b) or a != b:
        out.append(f"{at}: py={a!r:.80} go={b!r:.80}")


def comparable(body: Any, custom_rid: str | None) -> Any:
    body = json.loads(json.dumps(body))
    if isinstance(body, dict):
        if "request_id" in body and not custom_rid:
            body["request_id"] = "<generated>"
        for k in VOLATILE_META:
            if isinstance(body.get("meta"), dict) and k in body["meta"]:
                body["meta"][k] = "<clock>"
    return body


def compare_responses(case: DiffCase, py: dict[str, Any], go: dict[str, Any], gt: str | None) -> dict[str, Any]:
    diffs: list[str] = []
    if py["status"] != go["status"]:
        diffs.append(f"http_status: py={py['status']} go={go['status']}")

    custom_rid = case.headers.get("X-Request-ID")
    py_rid, go_rid = py["headers"].get("x-request-id"), go["headers"].get("x-request-id")
    if bool(py_rid) != bool(go_rid):
        diffs.append(f"x-request-id header present: py={bool(py_rid)} go={bool(go_rid)}")
    if custom_rid and go_rid != custom_rid:
        diffs.append("go did not echo the caller's X-Request-ID")
    for name, res, rid in (("py", py, py_rid), ("go", go, go_rid)):
        if rid and isinstance(res["body"], dict) and res["body"].get("request_id", rid) != rid:
            diffs.append(f"{name}: body request_id differs from its header")
    if py["headers"].get("retry-after") != go["headers"].get("retry-after"):
        diffs.append("retry-after header differs")

    pb, gb = comparable(py["body"], custom_rid), comparable(go["body"], custom_rid)
    deep_diff(pb, gb, "", diffs)

    summary: dict[str, Any] = {
        "case": case.name,
        "category": case.category,
        "fixture": case.fixture,
        "form": case.form,
        "py_status": py["status"],
        "go_status": go["status"],
        "py_elapsed_ms": py["elapsed_ms"],
        "go_elapsed_ms": go["elapsed_ms"],
        "classification": "IDENTICAL" if not diffs else "DIFF",
        "difference_count": len(diffs),
        "differences": diffs[:25],
    }
    if py["status"] == 200 and isinstance(pb, dict) and isinstance(pb.get("data"), list):
        summary["methods"] = [p.get("method") for p in pb["data"]]
        summary["lines"] = sum(len(p.get("lines") or []) for p in pb["data"])
        summary["characters"] = sum(len(p.get("text") or "") for p in pb["data"])
    elif isinstance(pb, dict) and isinstance(pb.get("error"), dict):
        summary["py_error_code"] = pb["error"].get("code")
        details = pb["error"].get("details") or {}
        if "limit" in details:
            summary["py_error_limit"] = details["limit"]
    return summary


# ---------------------------------------------------------------------------
# STEP 3: Go OCR operational lifecycle verification
# ---------------------------------------------------------------------------

def run_lifecycle_checks(go_srv: ManagedServer, go_temp: Path, corpus_dir: Path, run_dir: Path) -> dict[str, Any]:
    results: dict[str, Any] = {}

    # 3A: Temp dir & worker state right after full 62-case corpus batch
    time.sleep(0.5)
    assert go_srv.proc is not None
    batch_leftover_tmp = list_temp_entries(go_temp)
    batch_leftover_procs = list_descendant_workers(go_srv.proc.pid)
    results["post_corpus_batch"] = {
        "temp_dir_entries": batch_leftover_tmp,
        "temp_dir_clean": len(batch_leftover_tmp) == 0,
        "lingering_workers": batch_leftover_procs,
        "zero_lingering_workers": len(batch_leftover_procs) == 0,
    }

    # 3B: Concurrent burst (6 concurrent PDF/PNG requests across 2 slots + 6 queue)
    burst_files = [
        ("multipage_5p_mixed.pdf", "application/pdf", {"mode": "auto", "languages": "eng"}),
        ("scanned_en.pdf", "application/pdf", {"mode": "ocr", "languages": "eng"}),
        ("digital_id.pdf", "application/pdf", {"mode": "auto", "languages": "ind"}),
        ("png_bilingual.png", "image/png", {"languages": "ind,eng", "detail": "word"}),
        ("mixed_3page.pdf", "application/pdf", {"mode": "auto", "languages": "eng"}),
        ("scanned_id.pdf", "application/pdf", {"mode": "auto", "languages": "ind"}),
    ]

    def _one_req(item: tuple[str, str, dict[str, str]]) -> dict[str, Any]:
        fname, ctype, form = item
        raw = (corpus_dir / fname).read_bytes()
        t0 = time.perf_counter()
        r = httpx.post(
            f"{go_srv.url}/api/v1/ocr/extract",
            headers={"X-API-Key": API_KEY},
            files={"file": (fname, raw, ctype)},
            data=form,
            timeout=60.0,
        )
        return {"fixture": fname, "status": r.status_code, "elapsed_ms": round((time.perf_counter() - t0) * 1000, 1)}

    with concurrent.futures.ThreadPoolExecutor(max_workers=6) as pool:
        burst_out = list(pool.map(_one_req, burst_files))
    time.sleep(0.5)
    burst_tmp = list_temp_entries(go_temp)
    burst_procs = list_descendant_workers(go_srv.proc.pid)
    results["concurrent_burst"] = {
        "requests": burst_out,
        "all_200": all(x["status"] == 200 for x in burst_out),
        "temp_dir_entries": burst_tmp,
        "temp_dir_clean": len(burst_tmp) == 0,
        "lingering_workers": burst_procs,
        "zero_lingering_workers": len(burst_procs) == 0,
    }

    # 3C: Mid-flight client cancellation on slow 5-page scanned PDF
    slow_bytes = (corpus_dir / "lifecycle_5p_scanned.pdf").read_bytes()
    cancel_aborted = False
    cancel_t0 = time.perf_counter()
    try:
        # Send multipart POST and abort TCP read after 0.25s (server has received body and is running PDFium/Tesseract)
        with httpx.Client(timeout=httpx.Timeout(connect=5.0, write=10.0, read=0.25, pool=5.0)) as c:
            c.post(
                f"{go_srv.url}/api/v1/ocr/extract",
                headers={"X-API-Key": API_KEY},
                files={"file": ("lifecycle_5p_scanned.pdf", slow_bytes, "application/pdf")},
                data={"mode": "ocr", "languages": "eng"},
            )
    except httpx.ReadTimeout:
        cancel_aborted = True
    cancel_client_ms = round((time.perf_counter() - cancel_t0) * 1000, 1)
    # Give server a brief window to kill/reap the worker and remove its PrivateDir
    time.sleep(1.5)
    cancel_tmp = list_temp_entries(go_temp)
    cancel_procs = list_descendant_workers(go_srv.proc.pid)
    # Verify server immediately serves a follow-up request cleanly
    follow = httpx.post(
        f"{go_srv.url}/api/v1/ocr/extract",
        headers={"X-API-Key": API_KEY},
        files={"file": ("digital_en.pdf", (corpus_dir / "digital_en.pdf").read_bytes(), "application/pdf")},
        data={"languages": "eng"},
        timeout=15.0,
    )
    results["client_cancellation"] = {
        "client_aborted_mid_flight": cancel_aborted,
        "client_abort_ms": cancel_client_ms,
        "followup_request_status": follow.status_code,
        "temp_dir_entries": cancel_tmp,
        "temp_dir_clean": len(cancel_tmp) == 0,
        "lingering_workers": cancel_procs,
        "zero_lingering_workers": len(cancel_procs) == 0,
    }

    # 3D: Tight deadline timeout behavior (Go vs Python comparison with 0.05s deadline)
    timeout_go_temp = run_dir / "go-timeout-tmp"
    timeout_py_temp = run_dir / "py-timeout-tmp"
    timeout_go_temp.mkdir(parents=True, exist_ok=True)
    timeout_py_temp.mkdir(parents=True, exist_ok=True)

    go_t_srv = start_go_server(timeout_go_temp, run_dir, deadline_seconds=0.05)
    py_t_srv = start_py_server(timeout_py_temp, run_dir, deadline_seconds=0.05)
    try:
        t0 = time.perf_counter()
        go_t_resp = httpx.post(
            f"{go_t_srv.url}/api/v1/ocr/extract",
            headers={"X-API-Key": API_KEY},
            files={"file": ("lifecycle_5p_scanned.pdf", slow_bytes, "application/pdf")},
            data={"mode": "ocr", "languages": "eng"},
            timeout=15.0,
        )
        go_t_ms = round((time.perf_counter() - t0) * 1000, 1)

        t1 = time.perf_counter()
        py_t_resp = httpx.post(
            f"{py_t_srv.url}/api/v1/ocr/extract",
            headers={"X-API-Key": API_KEY},
            files={"file": ("lifecycle_5p_scanned.pdf", slow_bytes, "application/pdf")},
            data={"mode": "ocr", "languages": "eng"},
            timeout=15.0,
        )
        py_t_ms = round((time.perf_counter() - t1) * 1000, 1)

        time.sleep(1.0)
        assert go_t_srv.proc is not None
        go_t_tmp = list_temp_entries(timeout_go_temp)
        go_t_procs = list_descendant_workers(go_t_srv.proc.pid)
        py_t_tmp = list_temp_entries(timeout_py_temp)

        go_t_body = go_t_resp.json() if go_t_resp.headers.get("content-type", "").startswith("application/json") else {"raw": go_t_resp.text[:200]}
        py_t_body = py_t_resp.json() if py_t_resp.headers.get("content-type", "").startswith("application/json") else {"raw": py_t_resp.text[:200]}

        results["timeout_deadline_50ms"] = {
            "py_status": py_t_resp.status_code,
            "py_error": extract_error_info(py_t_body),
            "py_elapsed_ms": py_t_ms,
            "py_temp_dir_clean": len(py_t_tmp) == 0,
            "go_status": go_t_resp.status_code,
            "go_error": extract_error_info(go_t_body),
            "go_elapsed_ms": go_t_ms,
            "go_temp_dir_entries": go_t_tmp,
            "go_temp_dir_clean": len(go_t_tmp) == 0,
            "go_lingering_workers": go_t_procs,
            "go_zero_lingering_workers": len(go_t_procs) == 0,
            "status_parity_504": (py_t_resp.status_code == 504 and go_t_resp.status_code == 504),
            "error_parity": extract_error_info(py_t_body) == extract_error_info(go_t_body),
        }
    finally:
        go_t_srv.stop()
        py_t_srv.stop()

    # 3E: One slot and one waiting place: the third of three requests is refused alike by both.
    busy: dict[str, Any] = {}
    for side, start in (("py", start_py_server), ("go", start_go_server)):
        tmp = run_dir / f"{side}-busy-tmp"
        tmp.mkdir(parents=True, exist_ok=True)
        PROFILES["busy"] = {"FSA_OCR_MAX_CONCURRENT": "1", "FSA_OCR_MAX_QUEUED": "1"}
        srv = start(tmp, run_dir, profile="busy")
        try:
            def post(data: bytes, name: str) -> httpx.Response:
                return httpx.post(f"{srv.url}/api/v1/ocr/extract", headers={"X-API-Key": API_KEY},
                                  files={"file": (name, data, "application/pdf")},
                                  data={"mode": "ocr", "languages": "eng"}, timeout=60.0)
            with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
                running = pool.submit(post, slow_bytes, "slow.pdf")
                time.sleep(0.5)
                waiting = pool.submit(post, (corpus_dir / "scanned_en.pdf").read_bytes(), "waiting.pdf")
                time.sleep(0.5)
                refused = post((corpus_dir / "scanned_en.pdf").read_bytes(), "refused.pdf")
                others = [running.result().status_code, waiting.result().status_code]
            busy[side] = {
                "running_and_waiting_status": others,
                "third_status": refused.status_code,
                "third_error": extract_error_info(refused.json()),
                "retry_after": refused.headers.get("retry-after"),
                "connection": refused.headers.get("connection"),
            }
        finally:
            srv.stop()
    busy["parity"] = busy["py"] == busy["go"] and busy["go"]["third_status"] == 503
    results["queue_full"] = busy

    verdicts = {
        f"{section}.{key}": results[section][key]
        for section, keys in (
            ("post_corpus_batch", ("temp_dir_clean", "zero_lingering_workers")),
            ("concurrent_burst", ("all_200", "temp_dir_clean", "zero_lingering_workers")),
            ("client_cancellation", ("client_aborted_mid_flight", "temp_dir_clean", "zero_lingering_workers")),
            ("timeout_deadline_50ms", ("status_parity_504", "error_parity", "go_temp_dir_clean", "go_zero_lingering_workers")),
            ("queue_full", ("parity",)),
        )
        for key in keys
    }
    verdicts["client_cancellation.followup_200"] = results["client_cancellation"]["followup_request_status"] == 200
    results["verdicts"] = verdicts
    results["all_passed"] = all(v is True for v in verdicts.values())

    return results


# ---------------------------------------------------------------------------
# Main entrypoint
# ---------------------------------------------------------------------------

def main() -> int:
    parser = argparse.ArgumentParser(description="B-03 OCR & PDF Corpus Certification Harness")
    parser.add_argument("--generate-only", action="store_true", help="Only generate corpus fixtures and exit")
    parser.add_argument("--skip-lifecycle", action="store_true", help="Skip Step 3 lifecycle checks")
    parser.add_argument("--only", default="", help="Run only cases whose name contains this")
    parser.add_argument("--out", type=Path, default=EVIDENCE_PATH)
    args = parser.parse_args()

    manifest = generate_corpus(CORPUS_DIR)
    print(f"Generated {len(manifest)} corpus files in {CORPUS_DIR}")
    if args.generate_only:
        return 0

    for req_path in (PY_BIN, GO_BIN, PDFIUM_WORKER, TESSERACT_BIN, TESSDATA_DIR):
        if not req_path.exists():
            raise SystemExit(f"Required asset missing: {req_path}")

    cases = [c for c in build_cases() if args.only in c.name]
    run_dir = Path(tempfile.mkdtemp(prefix="fsa-ocr-cert-"))
    py_temp = run_dir / "py-tmp"
    go_temp = run_dir / "go-tmp"
    py_temp.mkdir()
    go_temp.mkdir()

    py_srv = start_py_server(py_temp, run_dir)
    go_srv = start_go_server(go_temp, run_dir)
    try:
        results: list[dict[str, Any]] = []
        done = 0
        with httpx.Client() as client:
            for profile in PROFILES:
                batch = [c for c in cases if c.profile == profile]
                if not batch:
                    continue
                if profile:
                    pair = []
                    for side, start in (("py", start_py_server), ("go", start_go_server)):
                        tmp = run_dir / f"{side}-{profile}-tmp"
                        tmp.mkdir()
                        pair.append(start(tmp, run_dir, profile=profile))
                else:
                    pair = [py_srv, go_srv]
                try:
                    for case in batch:
                        done += 1
                        py_res = send_case(client, pair[0].url, case, CORPUS_DIR)
                        go_res = send_case(client, pair[1].url, case, CORPUS_DIR)
                        gt = manifest[case.fixture]["ground_truth"] if case.fixture else None
                        cmp_res = compare_responses(case, py_res, go_res, gt)
                        results.append(cmp_res)
                        print(
                            f"[{done:03d}/{len(cases):03d}] {cmp_res['classification']:9s} {case.name:34s} "
                            f"py={cmp_res['py_status']} go={cmp_res['go_status']} {'; '.join(cmp_res['differences'][:2])[:190]}"
                        )
                finally:
                    if profile:
                        for srv in pair:
                            srv.stop()

        lifecycle = {}
        if not args.skip_lifecycle:
            print("\nRunning Step 3: Go OCR operational lifecycle checks...")
            lifecycle = run_lifecycle_checks(go_srv, go_temp, CORPUS_DIR, run_dir)
            print(json.dumps(lifecycle, indent=2))
    finally:
        py_srv.stop()
        go_srv.stop()
        shutil.rmtree(run_dir, ignore_errors=True)

    # Aggregate statistics
    by_class = {k: sum(1 for r in results if r["classification"] == k) for k in ("IDENTICAL", "DIFF")}
    by_category: dict[str, dict[str, int]] = {}
    for r in results:
        cat = by_category.setdefault(r["category"], {"total": 0, "identical": 0, "diff": 0})
        cat["total"] += 1
        cat["identical" if r["classification"] == "IDENTICAL" else "diff"] += 1

    report = {
        "generated_at_utc": datetime.now(timezone.utc).isoformat(),
        "environment": {
            "python_baseline": str(PY_REPO),
            "go_binary": str(GO_BIN),
            "pdfium_worker": str(PDFIUM_WORKER),
            "tesseract_binary": str(TESSERACT_BIN),
            "tessdata_dir": str(TESSDATA_DIR),
            "corpus_dir": str(CORPUS_DIR),
            "max_upload_bytes": MAX_UPLOAD_BYTES,
            "max_pdf_pages": MAX_PDF_PAGES,
        },
        "corpus_files_count": len(manifest),
        "total_cases": len(results),
        "summary_counts": by_class,
        "category_breakdown": by_category,
        "lifecycle_verification": lifecycle,
        "cases": results,
    }
    args.out.parent.mkdir(parents=True, exist_ok=True)
    args.out.write_text(json.dumps(report, indent=2) + "\n")
    print(f"\nSummary: {by_class} across {len(results)} cases ({len(manifest)} corpus files)")
    print(f"Evidence saved to {args.out}")
    lifecycle_ok = lifecycle.get("all_passed", True)
    return 0 if by_class["DIFF"] == 0 and lifecycle_ok else 1


if __name__ == "__main__":
    raise SystemExit(main())
