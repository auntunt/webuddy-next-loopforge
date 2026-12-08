"""Static JS/TS route and export facts; no project code is executed."""
import re
from pathlib import PurePosixPath
from .symbols import meaningful


def map_jsts(rp, text, m):
    from .codeindex import mask
    rp_posix = str(rp).replace('\\', '/')
    cm = mask(text, strings=False)

    def line(pos):
        return cm.count('\n', 0, pos) + 1

    def endpoint(method, path, pos, name='', stack='javascript'):
        m['endpoints'].append(dict(
            kind='http', method=method.upper(), path=path,
            handler=name or 'inline_%d' % line(pos), file=rp, line=line(pos), stack=stack,
        ))

    for match in re.finditer(r'\b(?:export\s+(?:default\s+)?(?:async\s+)?(?:function|class|const|let|var)\s+|(?:module\.exports|exports)\.)([A-Za-z_$][\w$]*)', cm):
        name = match.group(1)
        if meaningful(name):
            m['symbols'][name].append(dict(file=rp, line=line(match.start()), kind='export', fqn=name))
    for match in re.finditer(r'\bmodule\.exports\s*=\s*(\{[^}]*\}|[A-Za-z_$][\w$]*)', cm):
        for name in re.findall(r'(?:^|[,\{])\s*([A-Za-z_$][\w$]*)', match.group(1)):
            if meaningful(name):
                m['symbols'][name].append(dict(file=rp, line=line(match.start()), kind='export', fqn=name))
    for match in re.finditer(r'\b\w+\.(get|post|put|patch|delete|head|options|all|use)\s*\(\s*[\'"`]([^\'"`]+)[\'"`]', cm, re.I):
        endpoint(match.group(1), match.group(2), match.start())
    # Fastify's object registration form.
    for match in re.finditer(r'\.route\s*\(\s*\{([\s\S]*?)\}\s*\)', cm):
        body = match.group(1)
        method = re.search(r'method\s*:\s*[\'"]([A-Z]+)[\'"]', body, re.I)
        path = re.search(r'(?:url|path)\s*:\s*[\'"]([^\'"]+)[\'"]', body)
        if method and path:
            endpoint(method.group(1), path.group(1), match.start(), stack='fastify')
    # NestJS decorators, with a literal controller prefix.
    controller = re.search(r'@Controller\s*\(\s*[\'"]([^\'"]*)', cm)
    prefix = controller.group(1).strip('/') if controller else ''
    for match in re.finditer(r'@(Get|Post|Put|Patch|Delete|Head|Options|All)\s*\(\s*(?:[\'"]([^\'"]*)[\'"])?\s*\)', cm):
        endpoint(match.group(1), '/' + '/'.join(x for x in (prefix, (match.group(2) or '').strip('/')) if x), match.start(), stack='nestjs')
    if PurePosixPath(rp_posix).name in ('route.ts', 'route.js', 'route.tsx', 'route.jsx'):
        dirs = list(PurePosixPath(rp_posix).parts[:-1])
        if 'app' in dirs:
            dirs = dirs[dirs.index('app') + 1:]
        path = '/' + '/'.join(p for p in dirs if not (p.startswith('(') and p.endswith(')')))
        for match in re.finditer(r'\bexport\s+(?:(?:async\s+)?function\s+|const\s+)(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\b', cm):
            endpoint(match.group(1), path, match.start(), match.group(1), 'nextjs')
    for match in re.finditer(r'\b(?:http|https)\.createServer\s*\(', cm):
        endpoint('ANY', '<dispatcher>', match.start(), stack='node-http')
    for match in re.finditer(r'\bCREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:["`\[]?\w+["`\]]?\.)?["`\[]?([\w]+)["`\]]?|\bmodel\s+(\w+)\s*\{|@Entity\s*\(\s*[\'"]([^\'"]+)', cm, re.I):
        name = next(x for x in match.groups() if x)
        m['tables'][name.upper()].add(rp)
    for match in re.finditer(r'@Entity\s*\(\s*\)\s*(?:export\s+)?class\s+(\w+)', cm):
        m['tables'][match.group(1).upper()].add(rp)
