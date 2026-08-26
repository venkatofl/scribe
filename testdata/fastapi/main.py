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
    customer_email: str = Field(...)
    items: list[Item]
    total: float
    created_at: datetime
    status: str = "pending"


class CreateOrder(BaseModel):
    customer_email: str = Field(...)
    items: list[Item]


@router.get("/", response_model=list[Order])
async def list_orders(limit: int = Query(50), cursor: Optional[str] = None):
    """List orders.

    Returns a page of orders in reverse chronological order.
    """
    return []


@router.get("/{order_id}", response_model=Order)
async def get_order(order_id: UUID):
    """Fetch a single order by id."""
    return None


@router.post("/", response_model=Order, status_code=201)
async def create_order(payload: CreateOrder):
    """Create an order."""
    return None


@router.delete("/{order_id}", status_code=204)
async def cancel_order(order_id: UUID, reason=None):
    """Cancel an order. The reason argument is deliberately untyped."""
    return None


@app.get("/health")
def health() -> dict[str, str]:
    return {"status": "ok"}


app.include_router(router, prefix="/v1")
