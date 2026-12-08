"""Shared conservative filters for reverse-reference seeds."""
_GENERIC_NOISE_SYMBOLS = frozenset([
    'main', 'init', 'index', 'app', 'message', 'messages', 'error', 'errors', 'err',
    'data', 'config', 'status', 'state', 'run', 'new', 'get', 'set', 'list', 'test',
    'default', 'value', 'values', 'result', 'results', 'item', 'items', 'type', 'name',
    'id', 'ids', 'key', 'keys', 'file', 'files', 'path', 'url', 'ctx', 'req', 'res',
    'resp', 'body', 'args', 'opts', 'info', 'log', 'render', 'update', 'create', 'delete',
    'save', 'load', 'open', 'close', 'start', 'stop', 'handle', 'handler', 'check', 'parse',
    'format', 'read', 'write', 'send', 'build', 'make', 'copy', 'len', 'size', 'count',
    'time', 'now', 'server', 'client', 'helper', 'utils', 'common', 'base', 'core',
    'route', 'router', 'routes', 'model', 'models', 'schema', 'query', 'response',
    'request', 'payload', 'output', 'input', 'options', 'context', 'service', 'store',
    'cache', 'user', 'users', 'token', 'event', 'events', 'action', 'actions', 'dispatch',
    'execute', 'process', 'verify', 'validate', 'string', 'strings', 'bytes', 'setup',
    'next', 'prev', 'done', 'true', 'false', 'null', 'none', 'nil', 'self', 'this',
    'super', 'props', 'children',
])


def meaningful(name):
    return len(name) >= 3 and name.lower() not in _GENERIC_NOISE_SYMBOLS
