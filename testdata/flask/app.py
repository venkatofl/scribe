from flask import Blueprint, Flask, jsonify, request

app = Flask(__name__)
bp = Blueprint("catalog", __name__, url_prefix="/catalog")


@bp.route("/items", methods=["GET"])
def list_items():
    """List catalog items."""
    q = request.args.get("q")
    page = request.args["page"]
    return jsonify(items=[], q=q, page=page), 200


@bp.route("/items/<int:item_id>", methods=["GET", "DELETE"])
def item_detail(item_id):
    """Fetch or delete a single item."""
    return jsonify(id=item_id), 200


@bp.post("/items")
def create_item():
    """Create an item."""
    payload = request.get_json()
    if not payload:
        return jsonify(error="empty body"), 400
    return jsonify(payload), 201


@app.route("/healthz")
def healthz():
    return jsonify(status="ok"), 200


app.register_blueprint(bp, url_prefix="/v2")
