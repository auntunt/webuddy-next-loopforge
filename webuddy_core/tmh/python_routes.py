"""Literal AST route and ORM table registration. Never imports inspected modules."""
import ast


def extract_routes_and_tables(tree, rp):
    out, prefixes, tables = [], {}, []

    def literal(node):
        return node.value if isinstance(node, ast.Constant) and isinstance(node.value, str) else None

    def fname(node):
        return node.attr if isinstance(node, ast.Attribute) else node.id if isinstance(node, ast.Name) else ''

    def emit(method, path, node, name, kind='http'):
        out.append(dict(
            kind=kind, method=method, path=path, handler='py:' + rp + '.' + name,
            file=rp, line=node.lineno, stack='python-static',
        ))

    for node in ast.walk(tree):
        if isinstance(node, ast.Assign) and isinstance(node.value, ast.Call):
            call = node.value
            cfn = fname(call.func)
            if cfn in ('APIRouter', 'Blueprint'):
                prefix = next((literal(k.value) for k in call.keywords if k.arg in ('prefix', 'url_prefix')), '') or ''
                for target in node.targets:
                    if isinstance(target, ast.Name):
                        prefixes[target.id] = prefix
            elif cfn == 'Table' and call.args:
                tname = literal(call.args[0])
                if tname:
                    tables.append({'name': tname, 'line': node.lineno, 'kind': 'TABLE'})
        elif isinstance(node, ast.Call):
            cfn = fname(node.func)
            if cfn in ('include_router', 'register_blueprint') and node.args and isinstance(node.args[0], ast.Name):
                extra = next((literal(k.value) for k in node.keywords if k.arg in ('prefix', 'url_prefix')), None)
                if extra:
                    rname = node.args[0].id
                    prefixes[rname] = (extra.rstrip('/') + '/' + prefixes.get(rname, '').lstrip('/')).rstrip('/') or '/'
        elif isinstance(node, ast.ClassDef):
            is_django_model = any(
                (isinstance(b, ast.Attribute) and b.attr == 'Model') or (isinstance(b, ast.Name) and b.id == 'Model')
                for b in node.bases
            )
            tablename = None
            has_sa_cols = False
            for stmt in node.body:
                if isinstance(stmt, ast.Assign):
                    for tgt in stmt.targets:
                        if isinstance(tgt, ast.Name) and tgt.id == '__tablename__':
                            tablename = literal(stmt.value)
                elif isinstance(stmt, ast.ClassDef) and stmt.name == 'Meta':
                    for mstmt in stmt.body:
                        if isinstance(mstmt, ast.Assign):
                            for mtgt in mstmt.targets:
                                if isinstance(mtgt, ast.Name) and mtgt.id == 'db_table':
                                    db_tbl = literal(mstmt.value)
                                    if db_tbl:
                                        tablename = db_tbl
                elif isinstance(stmt, ast.Assign) and isinstance(stmt.value, ast.Call) and fname(stmt.value.func) in ('Column', 'mapped_column'):
                    has_sa_cols = True
            if tablename:
                tables.append({'name': tablename, 'line': node.lineno, 'kind': 'TABLE', 'class': node.name})
            elif is_django_model or has_sa_cols:
                tables.append({'name': node.name, 'line': node.lineno, 'kind': 'TABLE', 'class': node.name})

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
                if name.lower() not in ('get', 'post', 'put', 'patch', 'delete', 'head', 'options', 'route', 'api_route', 'websocket'):
                    continue
                path = literal(call.args[0]) if call.args else next((literal(k.value) for k in call.keywords if k.arg in ('path', 'rule')), None)
                if path is None:
                    continue
                owner = fn.value.id if isinstance(fn.value, ast.Name) else ''
                path = prefixes.get(owner, '').rstrip('/') + '/' + path.lstrip('/')
                if name.lower() == 'websocket':
                    methods = ['WS']
                elif name.lower() in ('route', 'api_route'):
                    methods = ['GET']
                else:
                    methods = [name.upper()]
                for k in call.keywords:
                    if k.arg == 'methods' and isinstance(k.value, (ast.List, ast.Tuple)):
                        parsed = [literal(x) for x in k.value.elts if literal(x)]
                        if parsed:
                            methods = parsed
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
            elif name in ('path', 're_path', 'url') and len(node.args) >= 2 and literal(node.args[0]) is not None:
                emit('ANY', literal(node.args[0]), node, ast.unparse(node.args[1]))
            elif name == 'ArgumentParser':
                emit('CLI', rp, node, '__main__', 'cli')
        if isinstance(node, ast.If) and isinstance(node.test, ast.Compare):
            test = node.test
            if isinstance(test.left, ast.Name) and test.left.id == '__name__' and any(literal(x) == '__main__' for x in test.comparators) and any(isinstance(op, ast.Eq) for op in test.ops):
                emit('CLI', rp, node, '__main__', 'cli')
    return out, tables


def endpoints(tree, rp):
    out, _ = extract_routes_and_tables(tree, rp)
    return out
