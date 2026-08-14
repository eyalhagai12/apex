# Writing a strategy

A strategy upload is a single Python file (`user_strategy.py` once deployed)
that defines exactly one required top-level function:

```python
def generate_signal(bars: "np.ndarray") -> Signal:
    ...
```

Everything else - authenticating to Go, fetching bars, opening the trigger
stream, reporting the result back - is handled by the wrapper
(`strategy/pywrapper/wrapper.py`, written fresh next to your file on every
deploy). Your file should only ever touch `generate_signal`.

## `bars`

A `numpy.ndarray` of shape `(n, 6)`, oldest row first, columns:

| index | field  |
|-------|--------|
| 0     | time (unix seconds) |
| 1     | open   |
| 2     | high   |
| 3     | low    |
| 4     | close  |
| 5     | volume |

`n` is `APEX_BARS_WINDOW` (default 200) bars ending at the triggering bar.

## `Signal`

```python
from wrapper import Signal  # Buy, Sell, Hold
```

`generate_signal` must return one of `Signal.Buy`, `Signal.Sell`, or
`Signal.Hold`.

## Available libraries (`standard` profile)

`numpy`, `pandas`, `matplotlib`, `TA-Lib` (best-effort on Windows - see
`requirements-standard-talib.txt`), `requests` (used internally by the
wrapper; available to your code too if needed, though a strategy should
have no reason to make its own outbound calls).

## Examples

See `examples/sma_crossover.py` (fast/slow simple-moving-average cross) and
`examples/rsi_threshold.py` (RSI overbought/oversold) for two small, complete
`generate_signal` implementations.

## Local testing

`generate_signal` is a pure function of `bars` - test it directly without
deploying:

```python
import numpy as np
from user_strategy import generate_signal

bars = np.zeros((200, 6))
bars[:, 4] = np.linspace(100, 110, 200)  # closes ramping up
print(generate_signal(bars))
```
