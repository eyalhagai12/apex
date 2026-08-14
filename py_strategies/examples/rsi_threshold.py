"""Example user_strategy.py: RSI overbought/oversold threshold.

See ../WRITING_STRATEGIES.md for the contract this file implements.
"""

import numpy as np

from wrapper import Signal

RSI_PERIOD = 14
OVERSOLD = 30
OVERBOUGHT = 70


def _rsi(closes: np.ndarray, period: int) -> float:
    deltas = np.diff(closes[-(period + 1) :])
    gains = deltas.clip(min=0).mean()
    losses = (-deltas.clip(max=0)).mean()
    if losses == 0:
        return 100.0
    rs = gains / losses
    return 100.0 - (100.0 / (1.0 + rs))


def generate_signal(bars: np.ndarray) -> Signal:
    closes = bars[:, 4]

    if len(closes) < RSI_PERIOD + 1:
        return Signal.Hold

    rsi = _rsi(closes, RSI_PERIOD)

    if rsi < OVERSOLD:
        return Signal.Buy
    if rsi > OVERBOUGHT:
        return Signal.Sell
    return Signal.Hold
