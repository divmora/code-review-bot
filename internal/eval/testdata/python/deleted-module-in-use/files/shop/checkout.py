"""Checkout totals."""
from decimal import Decimal

from shop.rounding import round_cents


def total(lines: list[tuple[int, Decimal]], tax_rate: Decimal) -> Decimal:
    """Total of (quantity, unit price) lines with tax."""
    net = sum((qty * price for qty, price in lines), Decimal("0"))
    return round_cents(net * (1 + tax_rate))
