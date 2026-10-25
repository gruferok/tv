/* Линт-гейт сборки клиента (docs/07 §2): падает, если в client/js, client/css
 * или client/loader.js встретилась конструкция из client/es5-banned.json. Тот же список читает агент C07
 * харнесса tools/code-review — источник истины один.
 * Запуск: node client/tools/lint-es5.js [каталог]  (по умолчанию — client/) */
'use strict';

var fs = require('fs');
var path = require('path');

var ROOT = path.resolve(__dirname, '..', process.argv[2] || '.');
var BANNED = path.join(ROOT, 'es5-banned.json');

function readBanned() {
  var raw = fs.readFileSync(BANNED, 'utf8');
  var data = JSON.parse(raw);
  var out = { syntax: [], api: [], css: [] };
  Object.keys(data).forEach(function (key) {
    if (Array.isArray(data[key])) {
      data[key].forEach(function (v) { out[key] = out[key] || []; out[key].push(String(v)); });
    }
  });
  return out;
}

function walk(dir, exts, acc) {
  acc = acc || [];
  if (!fs.existsSync(dir)) { return acc; }
  fs.readdirSync(dir).forEach(function (name) {
    var full = path.join(dir, name);
    var stat = fs.statSync(full);
    if (stat.isDirectory()) {
      if (name === 'node_modules' || name === 'dist' || name === 'tools') { return; }
      walk(full, exts, acc);
      return;
    }
    if (exts.indexOf(path.extname(name)) >= 0) { acc.push(full); }
  });
  return acc;
}

function main() {
  var rules = readBanned();
  var files = walk(path.join(ROOT, 'js'), ['.js'], []).concat(walk(path.join(ROOT, 'css'), ['.css'], []));
  /* loader.js — первый исполняемый файл клиента и раньше был вне гейта: ES6 в нём
     проходил все проверки и убивал старт на ТВ (ревью 10 от 25.10.2026, п.10.1). */
  var loader = path.join(ROOT, 'loader.js');
  if (fs.existsSync(loader)) { files.push(loader); }
  var problems = [];

  files.forEach(function (file) {
    var text = fs.readFileSync(file, 'utf8');
    var lines = text.split('\n');
    var isCss = path.extname(file) === '.css';
    var groups = isCss ? ['css'] : ['syntax', 'api'];
    groups.forEach(function (group) {
      (rules[group] || []).forEach(function (pattern) {
        var re = new RegExp(pattern);
        lines.forEach(function (line, idx) {
          /* Строки-пояснения («запрещено», «banned») не считаем нарушением. */
          if (re.test(line) && !/(запрещ|banned|не используем|ES6|ES2015|полифил)/i.test(line)) {
            problems.push({
              file: path.relative(ROOT, file),
              line: idx + 1,
              rule: group + ': ' + pattern,
              text: line.trim().slice(0, 120)
            });
          }
        });
      });
    });
  });

  if (!problems.length) {
    console.log('ES5-гейт: чисто (' + files.length + ' файлов, правил ' +
      ((rules.syntax || []).length + (rules.api || []).length + (rules.css || []).length) + ')');
    return 0;
  }
  problems.forEach(function (p) {
    console.error(p.file + ':' + p.line + ' — ' + p.rule + '\n    ' + p.text);
  });
  console.error('ES5-гейт: ' + problems.length + ' нарушений — сборка остановлена (docs/07 §2)');
  return 1;
}

process.exit(main());
