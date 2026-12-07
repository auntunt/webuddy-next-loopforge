import json
import tempfile
import unittest
from pathlib import Path
from tmh.mapper import build_map
from tmh.query import impact, _names_defined_in
from tmh.flow import build_flows


class TestTMHPrecision(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)

    def put(self, name, text):
        path = self.root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)

    def test_go_routes_symbols_and_multiple_main(self):
        self.put('go.mod', 'module precision\ngo 1.22\n')
        self.put('cmd/wecollect/main.go', '''package main
func main() {
 r.GET("/api/gin", func(c *gin.Context) { CollectInvoices() })
 mux.HandleFunc("/api/http", func(w http.ResponseWriter, r *http.Request) {})
 http.Handle("/api/handler", &InvoiceHandler{})
 app.Get("/api/fiber", CollectInvoices)
 e.POST("/api/echo", CollectInvoices)
 mux.HandleFunc("/api/gorilla", CollectInvoices).Methods("POST")
}
func CollectInvoices() {}
type InvoiceHandler struct {}
func (h *InvoiceHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {}
''')
        self.put('cmd/other/main.go', 'package main\nfunc main() {}\n')
        m = build_map(self.root)
        routes = {(e['method'], e['path']) for e in m['endpoints']}
        for route in [('CLI', 'cmd/wecollect'), ('CLI', 'cmd/other'), ('GET', '/api/gin'),
                      ('ANY', '/api/http'), ('ANY', '/api/handler'), ('GET', '/api/fiber'),
                      ('POST', '/api/echo'), ('POST', '/api/gorilla'), ('ANY', '<dispatcher:InvoiceHandler>')]:
            self.assertIn(route, routes)
        self.assertIn('CollectInvoices', _names_defined_in(m, 'cmd/wecollect/main.go'))
        self.assertNotIn('main', m['symbols'])
        flows = build_flows(self.root, project_map=m)
        cli = [f for f in flows['flows'] if f['trigger'].startswith('CLI ')]
        self.assertEqual({f['file'] for f in cli}, {'cmd/wecollect/main.go', 'cmd/other/main.go'})

    def test_python_static_routes(self):
        self.put('api.py', '''from fastapi import APIRouter
router = APIRouter(prefix="/v1")
@router.get("/invoices")
async def read_invoices(): pass
bp = Blueprint("billing", __name__, url_prefix="/billing")
@bp.route("/pay", methods=["POST", "PUT"])
def pay_invoice(): pass
urlpatterns = [path("django/invoices", read_invoices)]
@click.command()
def invoice_cli(): pass
parser = ArgumentParser()
if __name__ == "__main__":
    invoice_cli()
''')
        m = build_map(self.root)
        routes = {(e['method'], e['path']) for e in m['endpoints']}
        for route in [('GET', '/v1/invoices'), ('POST', '/billing/pay'), ('PUT', '/billing/pay'),
                      ('ANY', 'django/invoices'), ('CLI', 'invoice_cli'), ('CLI', 'api.py')]:
            self.assertIn(route, routes)

    def test_js_routes_impact_and_noise(self):
        self.put('billing.ts', 'export async function ComputeInvoice() { return 3; }\n')
        self.put('routes.ts', 'app.post("/invoices", () => ComputeInvoice());\n')
        self.put('comment.ts', '// ComputeInvoice()\n/* ComputeInvoice */\n')
        self.put('app/api/invoices/route.ts', 'export async function GET() { return ComputeInvoice(); }\n')
        self.put('index.js', 'export const message = 1;\n')
        self.put('noise.ts', 'const message = index(main);\n')
        m = build_map(self.root)
        self.assertIn('ComputeInvoice', m['symbols'])
        routes = {(e['method'], e['path']) for e in m['endpoints']}
        self.assertIn(('POST', '/invoices'), routes)
        self.assertIn(('GET', '/api/invoices'), routes)
        result = impact(self.root, 'billing.ts')
        self.assertEqual({r['file'] for r in result['referenced_by']}, {'routes.ts', 'app/api/invoices/route.ts'})
        self.assertEqual(len(result['entrypoints_in_referrers']), 2)
        self.assertEqual(impact(self.root, 'index.js')['referenced_by'], [])

    def test_class_only_entrypoints_preserve_names(self):
        from tmh import config

        self.put('invoice.java', 'class InvoiceCommand {}\n')
        m = build_map(self.root)
        m['endpoints'] = []
        m['entrypoints'] = [
            dict(kind='cli', file='invoice.java', line=1, **{'class': 'InvoiceCommand'}),
            dict(kind='cli', file='invoice.java', line=1, name='', handler=None,
                 **{'class': 'InvoiceWorker'}),
        ]
        cache = config.tmh_dir(self.root) / 'map.json'
        cache.parent.mkdir(parents=True, exist_ok=True)
        cache.write_text(json.dumps(m))

        entries = impact(self.root, 'invoice.java')['entrypoints_in_referrers']
        self.assertEqual({e['name'] for e in entries}, {'InvoiceCommand', 'InvoiceWorker'})
        self.assertEqual(len(entries), 2)

    def test_graph_entries_deduplicated(self):
        import sqlite3
        from tmh.graph import graph_path
        self.put('specific.py', 'def CalculateInvoice(): pass\n')
        m = build_map(self.root)
        entry = dict(kind='cli', method='CLI', path='invoices', handler='CalculateInvoice', file='specific.py', line=1)
        m['endpoints'] = [entry]
        m['entrypoints'] = [entry]
        path = graph_path(self.root)
        path.parent.mkdir(parents=True, exist_ok=True)
        (path.parent / 'map.json').write_text(json.dumps(m))
        with sqlite3.connect(path) as db:
            db.execute('CREATE TABLE nodes(id TEXT, kind TEXT, name TEXT, file TEXT, line INT, data TEXT)')
            db.execute('INSERT INTO nodes VALUES(?,?,?,?,?,?)', ('ep:1', 'ep', 'CLI invoices', 'specific.py', 1,
                       json.dumps(dict(entry_kind='cli', handler='CalculateInvoice'))))
        self.assertEqual(len(impact(self.root, 'specific.py')['entrypoints_in_referrers']), 1)


if __name__ == '__main__':
    unittest.main()
