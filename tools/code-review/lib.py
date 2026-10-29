"""Общие утилиты агентов верификации кода (tools/code-review).

Агенты независимы: каждый получает только копию репозитория и свой мандат.
Здесь — разбор файлов, разбор Go/JS через tree-sitter/esprima и конструктор находок.

Находки бывают трёх уровней:
  major   — расхождение с документацией/контрактом (обязательно к исправлению);
  minor   — расхождение с обоснованием (нужно либо исправить, либо явно обосновать);
  info    — замечание/наблюдение (в том числе «фича ещё не реализована»).
Формат — как в tools/review: агент печатает JSON после маркера ===REVIEW-JSON===.
"""

import json
import os
import re
import sys

MARKER = "===REVIEW-JSON==="

EXT_GO = ".go"
EXT_JS = ".js"


def repo_root():
    """Корень проверяемого репозитория (агент запускается из временного рабочего каталога)."""
    if len(sys.argv) > 1:
        return os.path.abspath(sys.argv[1])
    return os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", ".."))


def walk_files(root, exts=None, skip_dirs=(".git", "node_modules", "dist", "build", ".last-run", "bin", "data", "logs")):
    """Все файлы репозитория с относительными путями в форме posix."""
    out = []
    for base, dirs, files in os.walk(root):
        dirs[:] = [d for d in dirs if d not in skip_dirs]
        for name in files:
            if exts and not name.endswith(tuple(exts)):
                continue
            p = os.path.join(base, name)
            rel = os.path.relpath(p, root).replace(os.sep, "/")
            out.append(rel)
    return sorted(out)


def read(root, rel):
    try:
        with open(os.path.join(root, rel), encoding="utf-8") as fh:
            return fh.read()
    except (OSError, UnicodeDecodeError):
        return ""


def read_bytes(root, rel):
    try:
        with open(os.path.join(root, rel), "rb") as fh:
            return fh.read()
    except OSError:
        return b""


def go_files(root):
    return walk_files(root, [EXT_GO])


def js_files(root):
    return walk_files(root, [EXT_JS])


def docs(root):
    """{путь: текст} по README.md и docs/**/*.md (кроме отчётов ревью — они цитируют код)."""
    out = {}
    for rel in walk_files(root, [".md"]):
        if not (rel == "README.md" or (rel.startswith("docs/") and "/specs/review" not in rel and "code-review-report" not in rel)):
            continue
        out[rel] = read(root, rel)
    return out


# ---------- Go ----------

_go_parser = None


def go_parser():
    """Парсер Go (tree-sitter). Кэшируется на процесс."""
    global _go_parser
    if _go_parser is None:
        try:
            from tree_sitter import Language, Parser  # импорт внутри функции: агент без дерева должен работать
            import tree_sitter_go
        except ImportError as exc:  # noqa: BLE001 - сообщение должно объяснять, что установить
            raise RuntimeError(
                "нет Python-парсеров Go: установите `pip install -r "
                "tools/code-review/requirements.txt` (tree_sitter, tree_sitter_go, esprima)"
            ) from exc

        _go_parser = Parser(Language(tree_sitter_go.language()))
    return _go_parser


def parse_go(source):
    """Возвращает корневой узел дерева (tree-sitter)."""
    return go_parser().parse(source.encode("utf-8")).root_node


def go_error_nodes(root):
    """Список узлов-ошибок разбора (пусто — файл синтаксически валиден)."""
    out = []
    stack = [root]
    while stack:
        node = stack.pop()
        if node.type == "ERROR" or node.is_missing:
            out.append(node)
            continue
        stack.extend(node.children)
    return out


def go_package(tree_root):
    """Имя пакета файла."""
    for child in tree_root.children:
        if child.type == "package_clause":
            return child.text.decode("utf-8", "replace").split()[-1]
    return ""


def go_imports(tree_root):
    """Импорты файла: список путей (без кавычек). Принимает корень дерева или исходный текст."""
    if isinstance(tree_root, (str, bytes)):
        tree_root = parse_go(tree_root if isinstance(tree_root, str) else tree_root.decode("utf-8"))
    out = []
    stack = [tree_root]
    while stack:
        node = stack.pop()
        if node.type == "import_spec":
            path_node = node.child_by_field_name("path")
            if path_node is not None:
                out.append(path_node.text.decode("utf-8", "replace").strip('"'))
            continue
        stack.extend(node.children)
    return out


def go_declarations(source):
    """Объявленные символы верхнего уровня: {имя: вид} (func/method/type/var/const)."""
    root = parse_go(source)
    out = {}
    for child in root.children:
        if child.type == "function_declaration":
            name = child.child_by_field_name("name")
            if name is not None:
                out[name.text.decode()] = "func"
        elif child.type == "method_declaration":
            name = child.child_by_field_name("name")
            if name is not None:
                recv = child.child_by_field_name("receiver")
                recv_txt = recv.text.decode("utf-8", "replace") if recv is not None else ""
                out[name.text.decode()] = "method" + recv_txt.replace(" ", "")
        elif child.type in ("type_declaration", "var_declaration", "const_declaration"):
            for spec in child.children:
                if spec.type in ("type_spec", "var_spec", "const_spec"):
                    name = spec.child_by_field_name("name")
                    if name is None and spec.children:
                        name = spec.children[0]
                    if name is not None:
                        out[name.text.decode()] = {"type_declaration": "type",
                                                   "var_declaration": "var",
                                                   "const_declaration": "const"}[child.type]
    return out


def go_func_signature(source, name):
    """Сигнатура функции по имени: (число параметров, variadic). Используется для проверки вызовов."""
    root = parse_go(source)
    for child in root.children:
        if child.type != "function_declaration":
            continue
        fname = child.child_by_field_name("name")
        if fname is None or fname.text.decode() != name:
            continue
        params = child.child_by_field_name("parameters")
        if params is None:
            return 0, False
        count, variadic = 0, False
        for p in params.children:
            if p.type in ("parameter_declaration",):
                names = [c for c in p.children if c.type == "identifier"]
                types = [c for c in p.children if c.type in ("type_identifier", "pointer_type", "slice_type",
                                                             "variadic_parameter_declaration",
                                                             "qualified_type", "map_type", "interface_type",
                                                             "struct_type", "array_type", "function_type",
                                                             "channel_type", "generic_type")]
                if "variadic_parameter_declaration" in [c.type for c in p.children]:
                    variadic = True
                n = len([c for c in p.children if c.type == "identifier"])
                if n == 0 and types:
                    n = 1
                count += max(n, 1) if (types or n) else 0
        return count, variadic
    return None, False


def go_calls(source):
    """Вызовы вида pkg.Func(...) и просто Func(...): [(имя, число аргументов, строка)]."""
    root = parse_go(source)
    text_lines = source.split("\n")
    out = []
    stack = [root]
    while stack:
        node = stack.pop()
        if node.type == "call_expression":
            fn = node.child_by_field_name("function")
            args = node.child_by_field_name("arguments")
            if fn is not None:
                name = fn.text.decode("utf-8", "replace")
                nargs = 0
                if args is not None:
                    nargs = len([c for c in args.children if c.type not in ("(", ")", ",")])
                line_no = node.start_point[0] + 1
                line = text_lines[line_no - 1].strip() if line_no - 1 < len(text_lines) else ""
                if re.match(r"^[A-Za-z_][A-Za-z0-9_.]*$", name):
                    out.append((name, nargs, line_no, line))
            # Спускаемся и внутрь вызова: там бывают вложенные вызовы (writeJSON(w, ok, pkg.F(x))).
            stack.extend(node.children)
            continue
        stack.extend(node.children)
    return out


# ---------- JS ----------

def parse_js_es5(source):
    """Разбор JS как ES5 (esprima). Возвращает (ok, сообщение)."""
    try:
        import esprima
    except ImportError:
        return True, "esprima не установлен — проверка пропущена"
    try:
        esprima.parseScript(source, {"tolerant": False})
        return True, ""
    except Exception as exc:  # noqa: BLE001 - сообщение нужно целиком
        return False, str(exc)


# ---------- находки ----------

def finding(severity, path, line, title, detail="", recommendation="", confidence="high"):
    return {
        "severity": severity,
        "path": path,
        "line": int(line or 0),
        "title": title,
        "detail": detail,
        "recommendation": recommendation,
        "confidence": confidence,
    }


def emit(agent, findings, extra=None):
    payload = {"agent": agent, "findings": findings}
    if extra:
        payload["extra"] = extra
    print(MARKER)
    print(json.dumps(payload, ensure_ascii=False))


def main(agent, run):
    """Точка входа агента: main("C01-...", run)."""
    root = repo_root()
    try:
        findings = run(root) or []
    except Exception as exc:  # noqa: BLE001 - падение агента не должно ломать прогон
        import traceback

        findings = [finding("major", "", 0, "Агент упал при проверке", traceback.format_exc()[-1500:] + f"\n{exc}")]
    emit(agent, findings)
