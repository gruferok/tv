#Requires -Version 5.1
<#
  build-client.ps1 — сборка клиента ТВ в .wgt (docs/07 §3, Sprint 1).

  Что делает по шагам:
    1. читает tools/tv.env: адрес ПК для allow-navigation и порты orc;
    2. прогоняет линт-гейт ES5 — node client/tools/lint-es5.js (список запретов из client/es5-banned.json);
    3. при ключе -Bundle собирает бандл esbuild и babel под chrome 47 и снова гоняет линт-гейт;
    4. готовит каталог client/dist/package, подставляя версию и адрес сервера в config.xml;
    5. пакует .wgt через tizen CLI, результат — client/dist/orc-tv.wgt.

  Примеры:
    .\tools\build-client.ps1 -Version 0.4.2
    .\tools\build-client.ps1 -Version 0.5.0 -Bundle -Minify
#>
[CmdletBinding()]
param(
    [string]$Version = '0.4.2',
    [string]$Profile = 'orc',
    [switch]$Bundle,
    [switch]$Minify,
    [switch]$KeepPackage,
    # Варианты для подбора на живом ТВ (ничего в коде править не нужно):
    #   -NoAvObject              — убрать <object type="application/avplayer"> из разметки;
    #                              плеер создаст его лениво перед avplay.open();
    #   -LegacyVideoVisibility   — вернуть старый способ скрытия слоя видео
    #                              (visibility вместо display): проверка, не мешает ли
    #                              отсутствие бокса самому плагину AVPlay.
    # Выбранный вариант пишется в version.json и печатается в конце сборки.
    [switch]$NoAvObject,
    [switch]$LegacyVideoVisibility
)

$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

$repoRoot  = Split-Path -Parent $PSScriptRoot
$clientDir = Join-Path $repoRoot 'client'
$distDir   = Join-Path $clientDir 'dist'
$pkgDir    = Join-Path $distDir 'package'
$wgtPath   = Join-Path $distDir 'orc-tv.wgt'
$envFile   = Join-Path $PSScriptRoot 'tv.env'

function Read-TvEnv {
    param([string]$Path)
    $values = @{}
    if (-not (Test-Path -LiteralPath $Path)) {
        return $values
    }
    foreach ($line in Get-Content -LiteralPath $Path -Encoding UTF8) {
        $trimmed = $line.Trim()
        if ($trimmed.Length -eq 0 -or $trimmed.StartsWith('#')) { continue }
        $idx = $trimmed.IndexOf('=')
        if ($idx -lt 1) { continue }
        $key = $trimmed.Substring(0, $idx).Trim()
        $val = $trimmed.Substring($idx + 1)
        $comment = $val.IndexOf(' #')
        if ($comment -ge 0) { $val = $val.Substring(0, $comment) }
        $values[$key] = $val.Trim()
    }
    return $values
}

function Require-Command {
    param([string]$Name, [string]$Hint)
    $cmd = Get-Command $Name -ErrorAction SilentlyContinue
    if (-not $cmd) {
        throw "Не найдена команда '$Name'. $Hint"
    }
    return $cmd
}

# Пишем UTF-8 БЕЗ BOM: в PowerShell 5.1 «-Encoding UTF8» добавляет BOM, а JSON.parse
# на BOM падает — клиент не видел ни версию, ни адрес сервера из сборки.
# Функция объявлена ЗДЕСЬ, до первого вызова: раньше она жила ниже по файлу,
# и сборки с -NoAvObject/-LegacyVideoVisibility падали на «Write-Utf8NoBom
# не распознана» (ревью 25.10.2026).
function Write-Utf8NoBom([string]$Path, [string]$Text, [switch]$NoNewline) {
    $enc = New-Object System.Text.UTF8Encoding($false)
    if (-not $NoNewline) { $Text = $Text + "`r`n" }
    [System.IO.File]::WriteAllText($Path, $Text, $enc)
    # Проверяем фактические байты файла: ReadAllText вернул бы строку, а не первый символ.
    $bytes = [System.IO.File]::ReadAllBytes($Path)
    if ($bytes.Length -ge 3 -and $bytes[0] -eq 0xEF -and $bytes[1] -eq 0xBB -and $bytes[2] -eq 0xBF) {
        throw "BOM попал в $Path — клиент не сможет прочитать файл (JSON.parse и version.json)."
    }
}

Write-Output "== сборка клиента orc TV, версия $Version =="

if (-not (Test-Path -LiteralPath $clientDir)) {
    throw "Нет каталога client — запустите скрипт из репозитория orc."
}

$tvEnv = Read-TvEnv -Path $envFile
if ($tvEnv.Count -eq 0) {
    Write-Warning "tools\tv.env не найден — скопируйте tools\tv.env.example в tools\tv.env (docs\10 §1)."
}
$orcHost = $tvEnv['ORC_HOST']
if (-not $orcHost) {
    throw "В tools\tv.env не задан ORC_HOST (адрес ПК с orc из tv.env.example) — без него нельзя заполнить allow-navigation."
}
if ($orcHost -eq '127.0.0.1' -or $orcHost -eq 'localhost' -or $orcHost -eq '::1') {
    # Этот адрес зашивается в приложение НА ТЕЛЕВИЗОРЕ: loopback там означает сам ТВ,
    # и клиент будет вечно стучаться в пустоту (экран со спиннером без текста).
    throw "ORC_HOST=$orcHost — loopback. Для телевизора нужен LAN-адрес этого ПК (например 192.168.1.10): поправьте tools\tv.env."
}
$apiPort = 8000
if ($tvEnv['ORC_API_PORT']) {
    $parsedPort = 0
    if ([int]::TryParse($tvEnv['ORC_API_PORT'], [ref]$parsedPort) -and $parsedPort -gt 0 -and $parsedPort -lt 65536) {
        $apiPort = $parsedPort
    } else {
        throw "ORC_API_PORT в tools\tv.env не похож на порт: $($tvEnv['ORC_API_PORT'])"
    }
}
$allowNavigation = 'http://' + $orcHost
Write-Output ("Адрес orc для телевизора: http://" + $orcHost + ':' + $apiPort + ' (зашивается в config.xml и version.json)')

# --- шаг 2: линт-гейт ES5 (обязателен всегда) ---
Require-Command -Name 'node' -Hint 'Установите Node.js 18+ для сборки клиента.' | Out-Null
$lint = Join-Path $clientDir 'tools\lint-es5.js'
& node $lint $clientDir
if ($LASTEXITCODE -ne 0) {
    throw "Линт-гейт ES5 не пройден — сборка остановлена (docs\07 §2)."
}
Write-Output 'ES5-гейт: пройден'

# Поведенческие гейты: линт проверяет синтаксис, а не «стартует ли приложение».
# Именно они поймали прошлый чёрный экран (порядок модулей в loader.js).
$bootTest = Join-Path $clientDir 'tools\test-boot.js'
if (Test-Path -LiteralPath $bootTest) {
    & node $bootTest
    if ($LASTEXITCODE -ne 0) {
        throw 'Гейт старта приложения (test-boot.js) не пройден — сборка остановлена.'
    }
    Write-Output 'Гейт старта: пройден'
}
$lifeTest = Join-Path $clientDir 'tools\test-view-lifecycle.js'
if (Test-Path -LiteralPath $lifeTest) {
    & node $lifeTest
    if ($LASTEXITCODE -ne 0) {
        throw 'Гейт жизненного цикла экранов не пройден — сборка остановлена.'
    }
}
$contractTest = Join-Path $clientDir 'tools\test-api-contract.js'
if (Test-Path -LiteralPath $contractTest) {
    & node $contractTest
    if ($LASTEXITCODE -ne 0) {
        throw 'Гейт контракта тел запросов не пройден — сборка остановлена.'
    }
}

# --- шаг 3: сборка бандла, если попросили ---
if ($Bundle) {
    Require-Command -Name 'npm' -Hint 'Нужен npm для esbuild/babel (client/package.json).' | Out-Null
    Push-Location $clientDir
    try {
        if (-not (Test-Path -LiteralPath (Join-Path $clientDir 'node_modules'))) {
            Write-Output 'npm install (первый раз, может занять минуту)'
            & npm install --no-audit --no-fund
            if ($LASTEXITCODE -ne 0) { throw 'npm install завершился с ошибкой.' }
        }
        $esbuildArgs = @('esbuild', 'loader.js', '--bundle', '--format=iife', '--target=chrome47',
                         '--outfile=dist/bundle.js')
        if ($Minify) { $esbuildArgs += '--minify' }
        & npx @esbuildArgs
        if ($LASTEXITCODE -ne 0) { throw 'esbuild завершился с ошибкой.' }
        & npx babel dist/bundle.js --out-file dist/bundle.es5.js --presets @babel/preset-env
        if ($LASTEXITCODE -ne 0) { throw 'babel завершился с ошибкой.' }
        & node $lint $clientDir
        if ($LASTEXITCODE -ne 0) { throw 'Линт-гейт не пройден после сборки бандла.' }
    } finally {
        Pop-Location
    }
    Write-Output 'Бандл собран: client\dist\bundle.es5.js'
}

# --- шаг 4: подготовка каталога пакета ---
if (Test-Path -LiteralPath $pkgDir) { Remove-Item -LiteralPath $pkgDir -Recurse -Force }
New-Item -ItemType Directory -Path $pkgDir -Force | Out-Null

$copyMap = @(
    @{ From = 'index.html';    To = 'index.html' },
    @{ From = 'loader.js';     To = 'loader.js' },
    @{ From = 'css';           To = 'css' },
    @{ From = 'js';            To = 'js' },
    @{ From = 'assets';        To = 'assets' },
    @{ From = 'config.xml';    To = 'config.xml' },
    @{ From = 'version.json';  To = 'version.json' }
)
foreach ($item in $copyMap) {
    $src = Join-Path $clientDir $item.From
    if (-not (Test-Path -LiteralPath $src)) {
        Write-Warning "в client нет $($item.From) — пропускаю"
        continue
    }
    Copy-Item -LiteralPath $src -Destination (Join-Path $pkgDir $item.To) -Recurse -Force
}

# --- варианты сборки для подбора на ТВ (docs/07 §2.1) ---
$variant = 'default'
if ($NoAvObject) {
    $indexPath = Join-Path $pkgDir 'index.html'
    $indexText = [System.IO.File]::ReadAllText($indexPath)
    # Убираем только сам элемент плагина; комментарий и слой #video остаются.
    $withoutObject = [regex]::Replace($indexText, '\s*<object\s+id="av-player"[^>]*>\s*</object>', '')
    if ($withoutObject -eq $indexText) {
        throw 'Ключ -NoAvObject задан, но в client\index.html не найден <object id="av-player"> — проверьте разметку.'
    }
    Write-Utf8NoBom -Path $indexPath -Text $withoutObject -NoNewline
    $variant = 'no-av-object'
    Write-Output 'Вариант сборки: без <object id="av-player"> (плеер создаст элемент сам)'
}
if ($LegacyVideoVisibility) {
    $cssPath = Join-Path $pkgDir 'css\base.css'
    $cssText = [System.IO.File]::ReadAllText($cssPath)
    # Правила добавляются в конец — они перекрывают display:none из base.css.
    $override = "`r`n/* вариант сборки: -LegacyVideoVisibility */`r`n#video { display: block !important; visibility: hidden; }`r`n#video.on { visibility: visible; }`r`n"
    Write-Utf8NoBom -Path $cssPath -Text ($cssText + $override) -NoNewline
    if ($variant -eq 'default') { $variant = 'legacy-visibility' } else { $variant = 'no-av-object+legacy-visibility' }
    Write-Output 'Вариант сборки: скрытие слоя видео через visibility (бокс сохраняется)'
}

# Если бандл собран — кладём его рядом, загрузчик подхватит в Sprint 5 (ADR-9).
$bundleFile = Join-Path $distDir 'bundle.es5.js'
if (Test-Path -LiteralPath $bundleFile) {
    Copy-Item -LiteralPath $bundleFile -Destination (Join-Path $pkgDir 'js\bundle.es5.js') -Force
}

# Подстановка версии и адреса сервера в манифест (docs/07 §3).
$configPath = Join-Path $pkgDir 'config.xml'
$configText = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8
$configText = $configText.Replace('__VERSION__', $Version).Replace('__ORC_HOST__', $allowNavigation)
Write-Utf8NoBom -Path $configPath -Text $configText -NoNewline
if ($configText.Contains('__VERSION__') -or $configText.Contains('__ORC_HOST__')) {
    throw 'В config.xml остались неподставленные заглушки — проверьте шаблон.'
}
$versionJson = Join-Path $pkgDir 'version.json'
# apiPort и built: клиент больше не угадывает порт (:8000 был зашит в store.js),
# а diagnose.ps1 по built/host внутри .wgt отличает свежий пакет от протухшего.
$builtStamp = (Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ')
Write-Utf8NoBom -Path $versionJson -Text ('{"version":"' + $Version + '","host":"' + $orcHost + '","apiPort":' + $apiPort + ',"variant":"' + $variant + '","built":"' + $builtStamp + '"}')
Write-Output "Пакет подготовлен: $pkgDir (allow-navigation $allowNavigation, вариант: $variant)"

# --- шаг 5: упаковка .wgt ---
Require-Command -Name 'tizen' -Hint 'Установите Tizen Studio CLI и создайте профиль подписи (см. docs\10 §1).' | Out-Null
Push-Location $distDir
try {
    & tizen package -t wgt -s $Profile -- $pkgDir
    if ($LASTEXITCODE -ne 0) {
        throw "tizen package не смог собрать .wgt (профиль '$Profile' создан? сертификат партнёра установлен?)."
    }
} finally {
    Pop-Location
}

$produced = Get-ChildItem -LiteralPath $pkgDir -Filter '*.wgt' -File | Select-Object -First 1
if (-not $produced) {
    throw "tizen package не создал .wgt в $pkgDir — проверьте вывод команды."
}
Move-Item -LiteralPath $produced.FullName -Destination $wgtPath -Force
if (-not $KeepPackage) {
    Remove-Item -LiteralPath $pkgDir -Recurse -Force
}
Write-Output ("Готово: " + $wgtPath + " (" + [Math]::Round((Get-Item -LiteralPath $wgtPath).Length / 1KB, 1) + " КБ, вариант: " + $variant + ")")
Write-Output 'Установка на ТВ: .\tools\deploy.ps1'
