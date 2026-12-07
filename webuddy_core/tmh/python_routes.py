"""Literal AST route registration. Never imports inspected modules."""
import ast


def endpoints(tree, rp):
    out, prefixes = [], {}
    def literal(node):
        return node.value if isinstance(node, ast.Constant) and isinstance(node.value, str) else None
    def fname(node):
        return node.attr if isinstance(node, ast.Attribute) else node.id if isinstance(node, ast.Name) else ''
    def emit(method, path, node, name, kind='http'):
        out.append(dict(kind=kind, method=method, path=path, handler='py:' + rp + '.' + name,
                        file=rp, line=node.lineno, stack='python-static'))
    for node in ast.walk(tree):
        if isinstance(node, ast.Assign) and isinstance(node.value, ast.Call):
            call = node.value
            if fname(call.func) in ('APIRouter', 'Blueprint'):
                prefix = next((literal(k.value) for k in call.keywords if k.arg in ('prefix', 'url_prefix')), '') or ''
                for target in node.targets:
                    if isinstance(target, ast.Name):
                        prefixes[target.id] = prefix
    for node in ast.walk(tree):
        if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef)):
            for decorator in node.decorator_list:
                call = decorator if isinstance(decorator, ast.Call) else None
                fn = call.func if call else decorator
                name = fname(fn)
                if name == 'command':
                    emit('CLI', node.name, node, node.name, 'cli')
                if not call or not isinstance(fn, ast.Attribute):
                    continue
                if name.lower() not in ('get', 'post', 'put', 'patch', 'delete', 'head', 'options', 'route'):
                    continue
                path = literal(call.args[0]) if call.args else next((literal(k.value) for k in call.keywords if k.arg in ('path', 'rule')), None)
                if path is None:
                    continue
                owner = fn.value.id if isinstance(fn.value, ast.Name) else ''
                path = prefixes.get(owner, '').rstrip('/') + '/' + path.lstrip('/')
                methods = [name.upper()] if name != 'route' else ['GET']
                for k in call.keywords:
                    if k.arg == 'methods' and isinstance(k.value, (ast.List, ast.Tuple)):
                        methods = [literal(x) for x in k.value.elts if literal(x)]
                for method in methods:
                    emit(method.upper(), path, node, node.name)
        if isinstance(node, ast.Call):
            name = fname(node.func)
            if name in ('Route', 'WebSocketRoute') and node.args and literal(node.args[0]) is not None:
                handler = node.args[1] if len(node.args) > 1 else next((k.value for k in node.keywords if k.arg == 'endpoint'), None)
                methods = next((k.value for k in node.keywords if k.arg == 'methods'), None)
                verbs = [literal(x) for x in methods.elts if literal(x)] if isinstance(methods, (ast.List, ast.Tuple)) else ['GET']
                for verb in verbs:
                    emit(verb.upper(), literal(node.args[0]), node, ast.unparse(handler) if handler else 'unknown')
            elif name in ('path', 're_path') and len(node.args) >= 2 and literal(node.args[0]) is not None:
                emit('ANY', literal(node.args[0]), node, ast.unparse(node.args[1]))
            elif name == 'ArgumentParser':
                emit('CLI', rp, node, '__main__', 'cli')
        if isinstance(node, ast.If) and isinstance(node.test, ast.Compare):
            test = node.test
            if isinstance(test.left, ast.Name) and test.left.id == '__name__' and any(literal(x) == '__main__' for x in test.comparators) and any(isinstance(op, ast.Eq) for op in test.ops):
                emit('CLI', rp, node, '__main__', 'cli')
    return out
