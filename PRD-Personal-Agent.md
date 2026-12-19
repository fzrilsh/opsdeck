# PRD: OpsDeck Personal AI Agent (Chat & Cascade Voice)

## 1. Tujuan & Batasan Ruang Lingkup

### 1.1 Tujuan Utama

Membangun fitur **Personal AI Agent** yang terintegrasi langsung ke dalam aplikasi web **OpsDeck (Go)** dengan dua antarmuka utama: **Chat Mode** (streaming teks) dan **Voice Call Mode** (percakapan suara dua arah layaknya telepon) menggunakan **suara custom hasil cloning sendiri (Pocket-TTS)** tanpa memakai Gemini Live API.

### 1.2 Prinsip Desain (Anti-Overengineering)

* **Single Binary Core:** Seluruh modul agent (Orchestrator, Memory, Tool Registry, Safety Gate) berada di dalam codebase backend Go OpsDeck (`internal/agent`).
* **Zero Extra Infrastructure:** Tidak ada microservice terpisah, tidak ada Redis/Kafka/message broker, tidak ada server vector DB terpisah, dan tidak ada VPN tambahan (memanfaatkan Outbound WebSocket yang sudah ada antara OpsDeck dan MacBook Agent).
* **Quota-First:** Memaksimalkan Free Tier Google AI Studio dan Groq dengan kontrol ukuran konteks yang ketat serta failover otomatis saat HTTP `429` atau `5xx`.

### 1.3 Non-Goals (Di Luar Ruang Lingkup)

* Tidak menggunakan Gemini Live API maupun Edge-TTS.
* Tidak membuat adapter WhatsApp atau aplikasi mobile native (menggunakan PWA OpsDeck yang sudah ada).
* Tidak meng-hardcode daftar tool bisnis/OS di dalam prompt; seluruh tool lokal didaftarkan secara dinamis oleh MacBook Agent saat handshake.

## 2. Arsitektur & Alur Data

### 2.1 Chat Mode Flow

1. Pengguna mengirim pesan teks dari halaman `/agent` di OpsDeck Web/PWA.
2. Backend Go mengambil maksimal 4 sampai 6 turn terakhir dari SQLite dan menjalankan **Auto-Recall Memory** (top-3 hasil hybrid search `sqlite-vec` + `FTS5`).
3. Backend Go mengirim request streaming (dengan daftar tool aktif dari **Dynamic Tool Registry**) ke model utama (`T2_DEFAULT`).
4. Token teks di-stream ke frontend via SSE atau WebSocket JSON.
5. Jika LLM mengeluarkan `tool_call`:
* Tool internal (`save_knowledge`, `query_knowledge`) dieksekusi langsung di backend Go.
* Tool lokal bertanda `destructive: false` diteruskan ke MacBook Agent via Outbound WebSocket.
* Tool bertanda `destructive: true` ditahan oleh **Safety Gate** dan memunculkan kartu **Approve / Reject** di UI sebelum dieksekusi.


6. Hasil tool (dipotong maksimal 3.500 karakter) dikembalikan ke LLM untuk menyusun jawaban akhir.

### 2.2 Voice Call Mode Flow (Cascade Pipeline)

1. Pengguna mengaktifkan mode Voice Call di UI `/agent`. Browser menangkap audio mikrofon (`16kHz`, mono) dengan `echoCancellation: true`, `noiseSuppression: true`, dan `autoGainControl: true`.
2. **Client-side VAD** (Voice Activity Detection) mendeteksi awal dan akhir ucapan pengguna (batas hening ~700 ms), lalu mengirim segmen audio (WAV/WebM kecil) ke Backend Go via `/ws/agent/voice`.
3. Backend Go meneruskan audio ke **Groq Whisper (`whisper-large-v3-turbo`)** untuk transkripsi cepat (fallback ke `gemini-transcribe-1` jika Groq gagal). Transkrip langsung dikirim ke UI sebagai bubble teks user.
4. Backend Go memanggil LLM Orchestrator dalam mode **streaming token** dengan tambahan instruksi gaya lisan (ringkas, tanpa markdown, tanpa blok kode).
5. **Sentence Streamer** di Backend Go memecah stream token menjadi klausa/kalimat utuh secara real-time, lalu langsung mengirim frame `tts_request` ke **MacBook Agent** via Outbound WebSocket tanpa menunggu seluruh jawaban LLM selesai.
6. **Pocket-TTS Engine** di MacBook Agent mensintesis suara custom (`suara-santai.wav`) menjadi potongan **Raw PCM 16-bit signed little-endian mono** dan mengirimkannya balik sebagai binary frame WebSocket ke OpsDeck Backend.
7. OpsDeck Backend langsung meneruskan frame binary PCM tersebut ke browser untuk diputar oleh **`AudioWorklet`** secara progresif.
8. **Barge-In (Memotong Omongan Agent):** Jika VAD browser mendeteksi pengguna mulai berbicara saat agent masih bersuara, browser langsung mengosongkan antrean buffer `AudioWorklet` dan mengirim sinyal `barge_in` ke Backend Go. Backend Go langsung membatalkan stream LLM aktif dan mengirim frame `tts_cancel` ke MacBook Agent agar proses sintesis berhenti seketika.

### 2.3 Graceful Degradation (Saat MacBook Agent Offline)

* Tool lokal milik MacBook Agent otomatis ditandai nonaktif dan tidak dikirim ke payload `tools` LLM.
* Jika pengguna menggunakan Voice Call Mode saat MacBook Agent offline, sistem tetap memproses STT dan LLM secara normal, menampilkan balasan dalam bentuk teks di layar, serta memberi indikator status `TTS Local Offline` (opsional fallback ringan ke `window.speechSynthesis` browser jika pengguna mengaktifkan toggle fallback).

## 3. Model Routing, Kuota & Kebijakan Failover

### 3.1 Pool Model & Urutan Failover

| Tier / Peran | Urutan Model (Primary  Failover) | Batas Utama yang Dijaga | Penggunaan |
| --- | --- | --- | --- |
| **`T2_DEFAULT`** | `gemini-3.5-flash-lite`  `gemini-3.1-flash-lite`  **Groq** | 1.000 RPD total, 15 RPM, 250K TPM | 90% interaksi harian, native tool calling, mode voice call |
| **`T3_HEAVY`** | `gemini-4-hydrogen`  `gemini-3.8-flash`  `gemini-3.6-flash`  `gemini-3-flash`  **Groq** | 80 RPD total, 5 RPM, 250K TPM | Dipicu manual lewat toggle/mode "Deep" di UI atau saat tugas desain/analisis kompleks |
| **`T1_UTILITY`** | `gemma-4-31b-it`  `gemma-4-26b-it`  **Groq** | 28.800 RPD, **wajib input kurang dari 4.000 token (TPM 16K)** | Judul sesi chat, ekstraksi ringkasan memori, klasifikasi pendek |
| **`EMBEDDING`** | `gemini-embedding-2`  `gemini-embedding-1` | 2.000 RPD total, 100 RPM | Vector embedding untuk tabel `memories_vec` |
| **`STT`** | **Groq** (`whisper-large-v3-turbo`)  `gemini-transcribe-1` | 300 RPD pada fallback | Transkripsi audio dari Voice Call Mode |

### 3.2 Aturan Failover & Hemat Token

* **Trigger Failover:** HTTP `429`, HTTP `500/502/503/504`, atau timeout lebih dari 15 detik. Model yang terkena `429` masuk cooldown lokal di memori selama 60 detik (untuk limit RPM/TPM) sebelum dicoba lagi.
* **Context Budget:** Setiap request hanya membawa system prompt + top-3 memori relevan + maksimal 6 pesan terakhir. Output tool yang terlalu panjang dipotong otomatis pada 3.500 karakter dengan penanda `[truncated]`.

## 4. Spesifikasi Modul Backend OpsDeck (`internal/agent`)

### 4.1 Struktur Package Go yang Disarankan

```text
internal/agent/
 config.go         # Mapping provider, API keys, pool model, batas token
 provider.go       # Unified LLM client (Google AI Studio + Groq) & failover logic
 stt.go            # Groq Whisper + Gemini Transcribe fallback client
 orchestrator.go   # Loop chat, native tool execution, sentence streaming
 registry.go       # Dynamic Tool Registry & Safety Gate state (pending approvals)
 memory.go         # SQLite store, sqlite-vec + FTS5 hybrid search (RRF)
 ws_bridge.go      # Multiplexing RPC & PCM stream di atas Outbound WS MacBook Agent
 handler.go        # HTTP/SSE & WebSocket endpoints untuk OpsDeck Web/PWA

```

### 4.2 Skema Database SQLite Minimal

Menyatu dengan file SQLite OpsDeck yang ada (atau satu file `agent.db` dengan mode `WAL`):

```sql
CREATE TABLE sessions (
  id TEXT PRIMARY KEY,
  title TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE TABLE messages (
  id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  role TEXT NOT NULL,           -- 'user' | 'assistant' | 'tool'
  content TEXT NOT NULL,
  tool_calls_json TEXT,         -- nullable
  tool_call_id TEXT,            -- nullable
  created_at INTEGER NOT NULL
);

CREATE TABLE memories (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  content TEXT NOT NULL,
  tags TEXT NOT NULL,           -- comma-separated lowercase tags
  created_at INTEGER NOT NULL
);

CREATE VIRTUAL TABLE memories_fts USING fts5(
  content,
  tags,
  content='memories',
  content_rowid='id'
);

-- Dimensi vektor disesuaikan dengan output gemini-embedding-2 (contoh: 768)
CREATE VIRTUAL TABLE memories_vec USING vec0(
  memory_id INTEGER PRIMARY KEY,
  embedding FLOAT[768]
);

```

### 4.3 Hybrid Memory Search & Auto-Recall

* Saat query masuk, backend menjalankan dua pencarian paralel: **Top-10 Vector Cosine Similarity** (`memories_vec`) dan **Top-10 Keyword BM25** (`memories_fts`).
* Skor digabung menggunakan **Reciprocal Rank Fusion (RRF)** (`score = 1/(60 + rank_vec) + 1/(60 + rank_fts)`).
* Ambil maksimal **Top-3** hasil yang melewati threshold relevansi minimum untuk disisipkan ke konteks prompt.
* Sediakan 2 built-in tool server-side yang selalu aktif: `save_knowledge(content, tags)` dan `query_knowledge(query)`.

### 4.4 Dynamic Tool Registry & Safety Gate

* **Built-in Tools** didaftarkan saat startup OpsDeck.
* **Remote Tools** didaftarkan otomatis saat MacBook Agent mengirim frame `register_tools`, dan langsung dibersihkan dari registry aktif saat koneksi WebSocket terputus.
* **Safety Gate:** Jika tool memiliki atribut `requires_confirmation: true`:
1. Backend membuat `approval_id` (UUID) dan menyimpannya di in-memory map dengan TTL 2 menit.
2. Backend mengirim event `approval_required` (`approval_id`, `tool_name`, `arguments_pretty`, `reason`) ke UI dan menahan goroutine eksekusi menggunakan channel.
3. Pengguna menekan **Approve** atau **Reject** melalui `POST /api/agent/approvals/{id}`.
4. Jika disetujui, eksekusi dilanjutkan; jika ditolak atau timeout, backend mengembalikan pesan `Tool execution rejected by user` ke LLM.



## 5. Protokol Multiplexing Outbound WebSocket (`OpsDeck  MacBook Agent`)

Semua komunikasi tetap menumpang satu koneksi Outbound WebSocket eksisting tanpa mengganggu pengiriman metrik sistem.

### 5.1 Text Frames (JSON Envelope)

```json
{
  "type": "metrics | register_tools | tool_call | tool_result | tts_request | tts_cancel | tts_end | tts_error",
  "request_id": "uuid-string",
  "payload": {}
}

```

**Kontrak Payload per Tipe:**

* `register_tools` (MacBook  OpsDeck saat connect):
```json
{
  "tts_available": true,
  "tts_sample_rate": 24000,
  "tools": [
    {
      "name": "string",
      "description": "string",
      "requires_confirmation": false,
      "parameters_schema": {}
    }
  ]
}

```


* `tool_call` (OpsDeck  MacBook): `{"name": "...", "arguments": {...}, "timeout_ms": 15000}`
* `tool_result` (MacBook  OpsDeck): `{"ok": true, "output": "...", "error": ""}`
* `tts_request` (OpsDeck  MacBook): `{"stream_id": "16-char-id", "seq": 1, "text": "Kalimat bersih tanpa markdown.", "is_final": false}`
* `tts_cancel` (OpsDeck  MacBook saat barge-in): `{"stream_id": "16-char-id"}`
* `tts_end` / `tts_error` (MacBook  OpsDeck): `{"stream_id": "16-char-id", "error": ""}`

### 5.2 Binary Frames (Audio PCM Stream: MacBook  OpsDeck)

Untuk menghindari overhead base64 (+33% ukuran payload dan beban CPU encode/decode), chunk audio dikirim langsung sebagai **WebSocket Binary Message** dengan header tetap 18 byte:

* Byte `0..15` (16 byte): ASCII `stream_id` (padded jika kurang dari 16 byte).
* Byte `16..17` (2 byte, uint16 big-endian): `flags` (`0x0001` = chunk PCM reguler, `0x0002` = chunk terakhir untuk `stream_id`).
* Byte `18..N`: Raw PCM 16-bit signed little-endian mono (`sample_rate` sesuai handshake `register_tools`).

### 5.3 Isolasi Concurrency di MacBook Agent

* Setiap `tool_call` dijalankan di goroutine terpisah dengan `context.WithTimeout` agar tidak memblokir pembacaan WebSocket maupun pengiriman metrik.
* Proses TTS menggunakan satu worker serial ber-mutex dengan `context.Context` yang bisa dibatalkan seketika saat frame `tts_cancel` masuk.

## 6. Spesifikasi Pocket-TTS Engine di MacBook Agent (Go)

Porting logika `server.py` ke modul Go di MacBook Agent wajib membawa parameter dan perbaikan berikut:

* **Konfigurasi Default:**
* Model: `hf://anak10thn/pocket-tts-indonesian/indonesian_6l.yaml`
* Voice prompt default: `./suara-santai.wav` (di-precompute sekali saat startup).
* Parameter: `temp=0.45`, `decode_steps=1` (configurable lewat env `TTS_STEPS`), `eos_threshold=-4.0`, `frames_after_eos=3`.
* DSP Timing: `comma_pause=140ms`, `period_pause=280ms`, `tail_silence=250ms`, `fade_in=20ms`, `fade_out=35ms`.


* **Text Sanitizer (Wajib Sebelum Clause Split):**
Hapus simbol markdown (`**`, `*`, ```, `#`, `- ` di awal baris) dan ubah newline `\n+` menjadi `. ` agar pembacaan alami.
* **Regex Clause Splitting yang Sudah Diperbaiki:**
Gunakan pola yang tidak memecah angka desimal, IP address, atau domain:
* Pecah hanya pada `,` `;` atau `.` `?` `!` yang diikuti spasi atau akhir string (`min_words = 6` sebelum merge kecuali akhir kalimat).


* **Anti-Click DSP & Raw PCM Output:**
Pertahankan teknik menahan 1 chunk (`prevChunk`) untuk menerapkan ramp linear `fade_in` (20 ms) di chunk pertama dan `fade_out` (35 ms) di chunk terakhir tiap klausa, lalu konversi float32 `[-1.0, 1.0]` ke Int16LE tanpa WAV header saat streaming via WebSocket.
* **Strategi Inference di Go:**
Prioritaskan integrasi **ONNX Runtime Go (`onnxruntime_go`)** jika model dapat diekspor ke ONNX secara stabil; jika ada kendala kompatibilitas operator PyTorch, bungkus inference mentah ke dalam sub-proses lokal super tipis yang dikontrol penuh lifecycle-nya oleh binary Go (via Unix socket/stdio) sambil tetap mempertahankan seluruh DSP, queue, sanitizer, dan WebSocket multiplexing di Go.

## 7. Spesifikasi Frontend OpsDeck Web / PWA

### 7.1 Navigasi & Layout (`/agent`)

* Tambah menu **`Agent`** di sidebar OpsDeck.
* Panel kiri (collapsible di mobile): Daftar riwayat sesi chat + tombol `New Chat` + indikator status koneksi `MacBook Agent (Online/Offline)` dan `Local TTS Ready`.
* Area utama: Tampilan percakapan bergaya ChatGPT/Gemini dengan streaming markdown, indikator status tool yang sedang berjalan (pill badge), dan kartu inline **Approve / Reject** untuk Safety Gate.

### 7.2 Voice Call Overlay

* Tombol ikon mikrofon/telepon di sebelah kotak input untuk masuk ke **Voice Call Mode** dalam sesi yang sama (seluruh transkrip percakapan suara tetap tercatat ke riwayat chat sesi tersebut).
* Menampilkan indikator status sederhana: `Listening`, `Transcribing`, `Thinking`, `Speaking`, serta tombol `Mute Mic` dan `End Call`.
* **Playback Engine:** Menggunakan `AudioWorkletNode` yang menerima array Int16LE dari binary WebSocket, mengonversi ke Float32 ring buffer, dan langsung memutarnya tanpa `decodeAudioData` (agar kompatibel 100% di Safari/iOS PWA maupun browser desktop).
* **Barge-In Trigger:** Saat pengguna mulai berbicara (VAD aktif) di state `Speaking`, frontend langsung memanggil `workletNode.port.postMessage({ type: "clear" })` dan mengirim `{"type": "barge_in"}` ke backend.

## 8. Rencana Implementasi Bertahap & Acceptance Criteria

### Fase 1: Fondasi Chat & Provider Pool

* **Deliverable:** Package `internal/agent` (SQLite schema, LLM client Google AI Studio + Groq failover, SSE streaming) dan UI `/agent` (Chat Mode + riwayat sesi).
* **Acceptance Criteria:** Chat streaming berjalan mulus di `gemini-3.5-flash-lite`; simulasi HTTP `429` otomatis berpindah ke `gemini-3.1-flash-lite` lalu Groq tanpa error di sisi pengguna.

### Fase 2: Memory, Dynamic Tool Registry & Safety Gate

* **Deliverable:** Integrasi `sqlite-vec` + `FTS5` (RRF auto-recall + built-in memory tools), multiplexing `register_tools`/`tool_call`/`tool_result` pada Outbound WebSocket MacBook Agent, dan UI kartu Approve/Reject.
* **Acceptance Criteria:**
* Tool lokal otomatis muncul saat MacBook Agent konek dan hilang dalam kurang dari 3 detik saat koneksi diputus.
* Metrik monitoring OpsDeck tetap masuk normal meski ada `tool_call` yang berjalan 10 detik.
* Tool destruktif tertahan sampai pengguna menekan Approve di UI.



### Fase 3: Pocket-TTS di MacBook Agent & Voice Call Mode

* **Deliverable:** Pocket-TTS Engine di MacBook Agent (streaming raw PCM binary frame + `tts_cancel`), integrasi Groq Whisper STT di OpsDeck Backend, sentence-level streamer, dan Voice Call UI dengan `AudioWorklet` + VAD + barge-in.
* **Acceptance Criteria:**
* Audio pertama mulai terdengar di browser sebelum seluruh paragraf jawaban LLM selesai di-generate (sentence streaming bekerja).
* Tidak ada bunyi klik/pop antar klausa, dan angka desimal (misal `1.89 GB`) tidak terpotong jeda titik.
* Memotong omongan agent saat sedang bicara langsung menghentikan suara di speaker dalam kurang dari 150 ms dan membatalkan sisa sintesis di MacBook Agent.
* Berfungsi di desktop browser dan PWA mobile (iOS/Android).
