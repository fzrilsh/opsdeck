import json
import os
import queue
import struct
import sys
import threading

# CRITICAL: Preserve fd 1 as our dedicated framed binary IPC pipe and redirect
# stdout (fd 1) -> stderr (fd 2) BEFORE importing torch/pocket_tts so no library
# logs can corrupt binary frames.
_proto_out = os.fdopen(os.dup(1), "wb", buffering=0)
os.dup2(2, 1)
sys.stdout = sys.stderr

import numpy as np  # noqa: E402
from pocket_tts import TTSModel  # noqa: E402

_out_lock = threading.Lock()
_cancel_lock = threading.Lock()
_cancelled_ids: set[str] = set()
_job_queue: queue.Queue = queue.Queue()


def _write_frame(tag: str, payload: bytes) -> None:
    header = struct.pack(">BI", ord(tag), len(payload))
    with _out_lock:
        _proto_out.write(header)
        if payload:
            _proto_out.write(payload)
        _proto_out.flush()


def _write_json(tag: str, obj: dict) -> None:
    _write_frame(tag, json.dumps(obj, separators=(",", ":")).encode("utf-8"))


def _is_cancelled(job_id: str) -> bool:
    with _cancel_lock:
        return job_id in _cancelled_ids


def _mark_cancelled(job_id: str) -> None:
    if not job_id:
        return
    with _cancel_lock:
        _cancelled_ids.add(job_id)
        if len(_cancelled_ids) > 256:
            # Keep bounded memory if many cancellations occur in long runs.
            oldest = next(iter(_cancelled_ids))
            _cancelled_ids.discard(oldest)


def _stdin_reader() -> None:
    try:
        for raw_line in sys.stdin:
            line = raw_line.strip()
            if not line:
                continue
            try:
                cmd = json.loads(line)
            except Exception:
                continue
            kind = cmd.get("cmd")
            if kind == "cancel":
                _mark_cancelled(str(cmd.get("id", "")))
            elif kind == "synth":
                _job_queue.put(cmd)
            elif kind == "quit":
                _job_queue.put(None)
                return
    except Exception:
        pass
    finally:
        _job_queue.put(None)


def main() -> None:
    config_path = os.getenv("TTS_CONFIG", "hf://anak10thn/pocket-tts-indonesian/indonesian_6l.yaml")
    voice_path = os.getenv("TTS_VOICE", os.path.expanduser("~/.config/opsdeck/voice.wav"))
    temp = float(os.getenv("TTS_TEMP", "0.3"))
    steps = int(os.getenv("TTS_STEPS", "1"))
    eos = float(os.getenv("TTS_EOS", "-4.0"))

    model = TTSModel.load_model(
        config=config_path,
        temp=temp,
        sampler_decode_steps=steps,
        eos_threshold=eos,
    )
    voice_state = model.get_state_for_audio_prompt(voice_path)

    _write_json("R", {"sample_rate": int(model.sample_rate)})

    t = threading.Thread(target=_stdin_reader, daemon=True)
    t.start()

    while True:
        cmd = _job_queue.get()
        if cmd is None:
            break
        job_id = str(cmd.get("id", ""))
        text = str(cmd.get("text", "")).strip()
        frames_after_eos = int(cmd.get("frames_after_eos", 3))
        if not job_id or not text:
            _write_json("D", {"id": job_id, "cancelled": True})
            continue
        if _is_cancelled(job_id):
            _write_json("D", {"id": job_id, "cancelled": True})
            continue

        was_cancelled = False
        try:
            for chunk in model.generate_audio_stream(
                voice_state,
                text,
                frames_after_eos=frames_after_eos,
            ):
                if _is_cancelled(job_id):
                    was_cancelled = True
                    break
                arr = chunk.detach().cpu().numpy().astype("<f4").reshape(-1)
                if arr.size == 0:
                    continue
                _write_frame("C", arr.tobytes())
            if _is_cancelled(job_id):
                was_cancelled = True
            _write_json("D", {"id": job_id, "cancelled": was_cancelled})
        except Exception as exc:
            _write_json("E", {"id": job_id, "error": str(exc)})


if __name__ == "__main__":
    main()
