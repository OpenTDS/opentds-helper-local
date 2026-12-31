# SPDX-License-Identifier: MIT
# Copyright (c) 2026 Test Data Services Pty. Ltd.
"""Waiting for a write to be seen.

Several services read DynamoDB with eventually consistent reads, or through an index: perf,
passkey, totp/get, webhook/list, the `remaining` count of webhook/pop and reset, recon/list and
recon/cyclepop. A read straight after a write can miss it, usually for well under a second. A test
that reads what it has just written says what it expects to see, and this gives it time to appear.
It hides nothing else: what is still wrong after `timeout` seconds fails, with the last answer.
"""
import time


def eventually(check, timeout=10):
    """check() -> its value, tried again while it raises AssertionError, for up to timeout seconds."""
    until, pause = time.monotonic() + timeout, 0.1
    while True:
        try:
            return check()
        except AssertionError:
            if time.monotonic() + pause > until:
                raise
        time.sleep(pause)
        pause = min(1, pause * 2)
