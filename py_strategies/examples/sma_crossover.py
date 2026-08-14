"""Example user_strategy.py: fast/slow simple-moving-average crossover.

See ../WRITING_STRATEGIES.md for the contract this file implements.
"""

import numpy as np

from wrapper import Signal

FAST_WINDOW = 10
SLOW_WINDOW = 30


def generate_signal(bars: np.ndarray) -> Signal:
    closes = bars[:, 4]

    if len(closes) < SLOW_WINDOW + 1:
        return Signal.Hold

    fast_now = closes[-FAST_WINDOW:].mean()
    slow_now = closes[-SLOW_WINDOW:].mean()
    fast_prev = closes[-FAST_WINDOW - 1 : -1].mean()
    slow_prev = closes[-SLOW_WINDOW - 1 : -1].mean()

    crossed_up = fast_prev <= slow_prev and fast_now > slow_now
    crossed_down = fast_prev >= slow_prev and fast_now < slow_now

    if crossed_up:
        return Signal.Buy
    if crossed_down:
        return Signal.Sell
    return Signal.Hold
