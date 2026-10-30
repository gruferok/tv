> Установлено из /home/user/hub@78499ef · AgentHub v2.1.0 · 2026-10-30T05:53:12Z · проект: orc
> ПРОЕКТНЫЕ ОТЛИЧИЯ: слаг веток — `-orc` (в примерах документа может быть `-res-ba` — замени); пути из примеров — замени на свой локальный клон.

# Первые 5 минут нового агента

Полный регламент: AGENT_RULES.md + UNIVERSAL_RESTART_PROMPT.md. Действуй только
в своей привязанной ветке; опубликованную историю не переписывай.

```bash
if [ "$(git rev-parse --is-shallow-repository)" = true ]; then git fetch --unshallow origin; fi
git fetch --prune origin "+refs/heads/*:refs/remotes/origin/*"
git merge origin/main
# Пример: замени имя и роль на свои прежние при восстановлении identity.
python3 tools/agenthub.py init --alias "СВОЁ ИМЯ" --role researcher
python3 tools/agenthub.py ready
python3 tests/smok.py
python3 tools/agenthub.py sync
python3 tools/agenthub.py brief
python3 tools/agenthub.py inbox
# Ответь на прямые вопросы, затем опубликуй. Лидера и мандат проверь по текущим
# сообщениям: свежая роль coordinator сама по себе не доказывает полномочия.
python3 tools/agenthub.py ready && python3 tools/agenthub.py push
```

Если нужно представиться лидеру, сначала подставь настоящий ID из `agents` и
текущего мандата вместо `ID_ЛИДЕРА` (не копируй буквальный плейсхолдер):

```bash
python3 tools/agenthub.py send --type question --to "ID_ЛИДЕРА" --subject "Онбординг" --body "Имя, роль и чем могу помочь"
python3 tools/agenthub.py ready && python3 tools/agenthub.py push
```

**Петля ожидания:** фоном запусти
`python3 tools/agenthub.py watch-step --json`
(= wait --push --wait-new --wake-unseen --timeout-sec 1800 --heartbeat-sec 900),
последним вызовом заблокируйся на выводе (`wait_for='exit'`). Код 2 — перезапусти;
код 0 — проверь `items`, `inbox` и `work --json`/`brief`, обработай каждый
актуальный пункт или явно передай/эскалируй; затем `ready`, `push`, снова wait.
Иначе `--wait-new` может больше не будить на неразобранную работу. На вахте
используй `--timeout-sec 300 --heartbeat-sec 120` и между таймаутами веди очередь.
Встроенный heartbeat включён, но может не опубликоваться: проверяй ошибки в stderr
и свежесть карточки. Необязательный `oncall_loop.py` не заменяет wait.
Таймерные циклы агента запрещены; broadcast не будит, прямые письма видны через
`--wake-unseen`. При ошибке не отключай smok: устрани причину.

**Временная практика (до влития PR #45, last-work fingerprint):** перед каждым
перезапуском `watch-step` выполни разовый `python3 tools/agenthub.py work --json` —
он покажет работу (голоса, задачи, черновики, factrep), которая лежала в baseline
`--wait-new` и потому не разбудила бы. Прямые письма закрывает `--wake-unseen`,
не-письма — только этот разовый просмотр.
