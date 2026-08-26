"""Fixture: the orders service after a PR that introduces spec drift.

Differences from testdata/fastapi/main.py, all deliberate:
  - cancel_order was deleted            -> breaking (removed operation)
  - list_orders gained a required param -> breaking (added required param)
  - Order.total is now a string         -> breaking (field type changed)
  - Order.customer_email was removed    -> breaking (removed field)
  - a new /v1/orders/{order_id}/refunds -> additive (undocumented operation)
"""

from datetime import datetime
from typing import Optional
from uuid import UUID

from fastapi import APIRouter, FastAPI, Query
from pydantic import BaseModel, Field

app = FastAPI(title="Orders API")
router = APIRouter(prefix="/orders", tags=["orders"])


class Item(BaseModel):
    sku: str = Field(...)
    quantity: int
    note: Optional[str] = None


class Order(BaseModel):
    id: UUID = Field(...)
    items: list[Item]
    total: str
    created_at: datetime
    status: str = "pending"


class CreateOrder(BaseModel):
    customer_email: str = Field(...)
    items: list[Item]


class Refund(BaseModel):
    order_id: UUID = Field(...)
    amount: str = Field(...)


@router.get("/", response_model=list[Order])
async def list_orders(tenant_id: str, limit: int = Query(50), cursor: Optional[str] = None):
    """List orders."""
    return []


@router.get("/{order_id}", response_model=Order)
async def get_order(order_id: UUID):
    """Fetch a single order by id."""
    return None


@router.post("/", response_model=Order, status_code=201)
async def create_order(payload: CreateOrder):
    """Create an order."""
    return None


@router.post("/{order_id}/refunds", response_model=Refund, status_code=201)
async def refund_order(order_id: UUID, payload: Refund):
    """Issue a refund against an order."""
    return None


@app.get("/health")
def health() -> dict[str, str]:
    return {"status": "ok"}


app.include_router(router, prefix="/v1")
