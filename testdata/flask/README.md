# Catalog API

## GET /catalog/items

Returns a paginated list of catalog items for the current tenant.

Query parameters:

- `q` — full-text search across item names and descriptions.
- `page` — 1-based page number. Defaults to 1.

Items are ordered by relevance when `q` is supplied, otherwise by SKU.

## POST /catalog/items

Creates a new catalog item. The request body must contain a unique `sku`
and a `price` in minor units. Returns 400 when the body is empty.
