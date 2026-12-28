"""Worker processes: each request's PDF or font work runs in one of a few
child processes, so an input that takes too long is stopped by killing its
process.
"""

from __future__ import annotations

import multiprocessing as mp
import os
import queue
import sys
import time
import traceback
from dataclasses import dataclass

from .errors import Problem

# A worker is replaced after this many jobs (a long-lived PDF library holds
# on to memory).
JOBS_PER_WORKER = 200
# How long a new worker may take to load its libraries, s. It is not the job's
# time: a job that meets a worker still starting has its whole limit after.
START_SECONDS = 10.0
# Each worker's data cap, MiB (PDF_TOOLS_WORKER_MEMORY_MIB; 0 turns it off).
DEFAULT_WORKER_MEMORY_MIB = 300


def _input(op: str) -> tuple[str, str]:
    """What the op reads, for its problem codes and details: font ops answer
    font_unreadable and font_timeout, the others pdf_…."""
    return ("font", "font") if op.startswith("font") else ("pdf", "PDF")


def _run(op: str, args: tuple, test_hooks: bool) -> object:
    from . import fonts, ops

    if op == "font-sanitize":
        return fonts.sanitize(*args)
    if op == "inspect":
        return ops.inspect(*args)
    if op == "strip-text":
        return ops.strip_text(*args)
    if op == "place":
        return ops.place(*args)
    if op == "render":
        return ops.render(*args)
    if test_hooks and op in ("sleep", "font-sleep"):
        time.sleep(float(args[0]))
        return b"slept"
    if test_hooks and op in ("die", "font-die"):
        os._exit(3)
    raise Problem("not_found", f"no operation {op}")


def _limit_memory(mib: int) -> None:
    """Caps the process's data (heap and private writable mappings), so a
    PDF that inflates to gigabytes fails here instead of filling the
    container. Linux enforces it; elsewhere it may be ignored."""
    if mib <= 0:
        return
    try:
        import resource

        limit = mib << 20
        resource.setrlimit(resource.RLIMIT_DATA, (limit, limit))
    except (ImportError, ValueError, OSError):
        pass


def main(conn, test_hooks: bool, memory_mib: int = 0) -> None:  # the child process
    # Load the libraries before the first job, then cap the memory.
    from . import fonts, ops  # noqa: F401

    _limit_memory(memory_mib)
    conn.send("ready")
    while True:
        try:
            msg = conn.recv()
        except (EOFError, OSError):
            return
        if msg is None:
            return
        op, args = msg
        try:
            conn.send(("ok", _run(op, args, test_hooks)))
        except Problem as p:
            conn.send(("problem", p.code, p.detail, p.extra))
        except MemoryError:
            kind, what = _input(op)
            conn.send(("problem", f"{kind}_unreadable", f"the {what} needs too much memory", {}))
        except Exception as exc:  # a library error on a hostile input
            traceback.print_exc(file=sys.stderr)
            kind, what = _input(op)
            conn.send(("problem", f"{kind}_unreadable", f"the {what} could not be processed ({exc.__class__.__name__})", {}))


@dataclass
class _Worker:
    process: mp.Process
    conn: object
    jobs: int = 0
    # Its libraries are loaded: it said so.
    ready: bool = False


def _memory_from_env() -> int:
    try:
        return int(os.environ.get("PDF_TOOLS_WORKER_MEMORY_MIB", str(DEFAULT_WORKER_MEMORY_MIB)))
    except ValueError:
        return DEFAULT_WORKER_MEMORY_MIB


class Pool:
    """A fixed number of workers; a job waits for a free one at most
    queue_wait seconds and runs at most timeout seconds, counted once the
    worker has started (START_SECONDS at most). Each worker's data
    is capped at memory_mib (0: no cap; None: PDF_TOOLS_WORKER_MEMORY_MIB,
    else 300)."""

    def __init__(
        self,
        size: int = 2,
        timeout: float = 15.0,
        queue_wait: float = 10.0,
        test_hooks: bool = False,
        memory_mib: int | None = None,
    ) -> None:
        self.size = size
        self.timeout = timeout
        self.queue_wait = queue_wait
        self.test_hooks = test_hooks
        self.memory_mib = _memory_from_env() if memory_mib is None else memory_mib
        self._ctx = mp.get_context("spawn")
        self._idle: queue.Queue[_Worker] = queue.Queue()
        self._closed = False
        for _ in range(size):
            self._idle.put(self._start())

    def _start(self) -> _Worker:
        parent, child = self._ctx.Pipe()
        proc = self._ctx.Process(
            target=main,
            args=(child, self.test_hooks, self.memory_mib),
            daemon=True,
            name="pdf-tools-worker",
        )
        proc.start()
        child.close()
        return _Worker(process=proc, conn=parent)

    @staticmethod
    def _stop(w: _Worker) -> None:
        try:
            w.process.kill()
        except Exception:
            pass
        w.process.join(timeout=5)
        try:
            w.conn.close()  # type: ignore[attr-defined]
        except Exception:
            pass

    def _replace(self, w: _Worker) -> _Worker:
        """A new worker for w. When none starts, w (stopped) stays in its
        place and the next job tries again: the pool never shrinks."""
        self._stop(w)
        if self._closed:
            return w
        try:
            return self._start()
        except Exception:
            traceback.print_exc(file=sys.stderr)
            return w

    def run(self, op: str, *args: object, timeout: float | None = None) -> object:
        """Runs op on a free worker; timeout (s) shortens the pool's for this
        job."""
        limit = self.timeout if timeout is None else min(self.timeout, timeout)
        try:
            w = self._idle.get(timeout=self.queue_wait)
        except queue.Empty:
            raise Problem("busy", "every worker is busy") from None
        try:
            w, outcome = self._job(w, op, args, limit)
        finally:
            if not self._closed:
                self._idle.put(w)
        if isinstance(outcome, Problem):
            raise outcome
        if outcome[0] == "ok":
            return outcome[1]
        _, code, detail, extra = outcome
        raise Problem(code, detail, **extra)

    @staticmethod
    def _started(w: _Worker) -> bool:
        """Waits for a new worker to be ready; False, with why on stderr,
        when it dies first or takes longer than START_SECONDS."""
        why = f"took longer than {START_SECONDS:g} s to start"
        try:
            if w.conn.poll(START_SECONDS):  # type: ignore[attr-defined]
                w.conn.recv()  # type: ignore[attr-defined]
                w.ready = True
        except (EOFError, OSError):
            w.process.join(timeout=1)
            why = f"died while it started (exit code {w.process.exitcode})"
        if not w.ready:
            print(f"pdf-tools: a worker {why}", file=sys.stderr, flush=True)
        return w.ready

    def _job(self, w: _Worker, op: str, args: tuple, timeout: float) -> tuple[_Worker, object]:
        """Runs one job on w; answers the worker to put back (w or its
        replacement) and the reply or a Problem."""
        if not w.process.is_alive():
            w = self._replace(w)
            if not w.process.is_alive():
                return w, Problem("internal", "no worker could be started")
        if not w.ready and not self._started(w):
            w = self._replace(w)
            return w, Problem("internal", "no worker could be started")
        try:
            w.conn.send((op, args))  # type: ignore[attr-defined]
        except (OSError, EOFError, ValueError):
            # The worker went away before the job: not the client, not the PDF.
            w = self._replace(w)
            return w, Problem("internal", "the worker could not take the job")
        kind, what = _input(op)
        if not w.conn.poll(timeout):  # type: ignore[attr-defined]
            w = self._replace(w)
            return w, Problem(f"{kind}_timeout", f"the {what} took longer than {timeout:g} s")
        try:
            reply = w.conn.recv()  # type: ignore[attr-defined]
        except (EOFError, OSError):
            # It died on this PDF (its memory cap, a crash in a library): the
            # same PDF would do it again.
            w = self._replace(w)
            return w, Problem(f"{kind}_unreadable", f"reading the {what} stopped its worker (memory or a crash)")
        w.jobs += 1
        if w.jobs >= JOBS_PER_WORKER:
            w = self._replace(w)
        return w, reply

    def close(self) -> None:
        self._closed = True
        while True:
            try:
                w = self._idle.get_nowait()
            except queue.Empty:
                break
            try:
                w.conn.send(None)  # type: ignore[attr-defined]
            except Exception:
                pass
            self._stop(w)
