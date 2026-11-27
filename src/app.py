from flask import Flask, jsonify, request, Response, render_template
from flask_basicauth import BasicAuth
import os

import const
from utils import flatten, logging
from db import g
from models import Backup, User, Channel, Block
from r2_stuff import r2_stuff


app = Flask(__name__)

# basic auth
# ==========
app.config['BASIC_AUTH_USERNAME'] = os.environ.get('BASIC_AUTH_USERNAME')
app.config['BASIC_AUTH_PASSWORD'] = os.environ.get('BASIC_AUTH_PASSWORD')

basic_auth = BasicAuth(app)

# routes
# ======
@app.route('/backup/reset', methods=['POST'])
@basic_auth.required
def backup_reset():
    if request.method == 'POST':
        b = Backup()
        b.clear_logfile()
        b.clear_db()
        res = b.go_for_it(test_mode=False)
        return jsonify(res)

@app.route('/backup', methods=['POST'])
@basic_auth.required
def backup():
    if request.method == 'POST':
        b = Backup()
        res = b.go_for_it(test_mode=False)
        return jsonify(res)
        return "ok"

@app.route('/jsonblock/<int:block_id>', methods=['GET'])
def jsonblock(block_id):
    res = g.run("""MATCH (b:Block {id: {block_id}})
        RETURN b as data""",
        block_id=block_id
    ).data()
    if (len(res) == 0):
        return jsonify('nope')
    else:
        return jsonify(r2_stuff.download_props(dict(res[0]['data'])))

@app.route('/blocks')
@app.route('/blocks/<int:page>')
@basic_auth.required
def route_all(page=1):
    per = request.args.get('per') or 500
    try:
        limit = int(per)
    except ValueError:
        limit = 500

    skip = (page - 1) * limit
    
    if request.args.get('channel'):
        blocks = g.run("""MATCH (b:Block), (b)-[:CONNECTS_TO]-(c:Channel {id: {channel_id}})
            RETURN b as data, collect({id: c.id, title: c.title, slug: c.slug, user_slug: c.user_slug, status: c.status}) as channels
            ORDER BY b.connected_at DESC
            SKIP {skip}
            LIMIT {limit}""",
            channel_id=int(request.args.get('channel')),
            skip=skip,
            limit=limit,
        ).data()

        this_channel = g.run("""MATCH (c:Channel {id: {channel_id}})
            RETURN c.title as title, c.slug as slug, c.user_slug as user_slug, c.length as length
            LIMIT 1""",
            channel_id=int(request.args.get('channel')),
        ).data()[0]
    elif request.args.get('nsfw'):
        blocks = g.run("""MATCH (b:Block), (b)-[:CONNECTS_TO]-(c:Channel)
            RETURN b as data, collect({id: c.id, title: c.title, slug: c.slug, user_slug: c.user_slug, status: c.status}) as channels
            ORDER BY b.connected_at DESC
            SKIP {skip}
            LIMIT {limit}""",
            skip=skip,
            limit=limit,
        ).data()

        this_channel = None
    else:
        blocks = g.run("""MATCH (b:Block), (b)-[:CONNECTS_TO]-(c:Channel)
            WHERE c.status <> 'private'
            RETURN b as data, collect({id: c.id, title: c.title, slug: c.slug, user_slug: c.user_slug, status: c.status}) as channels
            ORDER BY b.connected_at DESC
            SKIP {skip}
            LIMIT {limit}""",
            skip=skip,
            limit=limit,
        ).data()

        this_channel = None

    for block in blocks:
        block['data'] = r2_stuff.download_props(dict(block['data']))

    channels = g.run("""MATCH (c:Channel)
        RETURN c.id as id, c.title as title, c.status as status
        ORDER BY c.added_to_at DESC""",
    ).data()

    pagination_previous_arg = '?channel=' + request.args.get('channel') if request.args.get('channel') else ''
    pagination_previous = '/blocks/' + str(page - 1) + pagination_previous_arg if page != 1 else None

    pagination_next_arg = '?channel=' + request.args.get('channel') if request.args.get('channel') else ''
    pagination_next = '/blocks/' + str(page + 1) + pagination_next_arg if len(blocks) == 500 else None

    return render_template(
        'blocks.html',
        blocks=blocks,
        channels=channels,
        this_channel=this_channel,
        pagination_previous=pagination_previous,
        pagination_next=pagination_next
    )


if __name__ == '__main__':
    app.run(host='0.0.0.0', port=80, debug=True)