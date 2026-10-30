#Requires -Version 5.1
<#
  deploy.ps1 — установка клиента на телевизор (docs/07 §3, docs/10 §1, Sprint 1).

  Что делает:
    1. читает TV_IP, SDB_PORT, TV_APP_ID и TV_PACKAGE из tools/tv.env;
    2. при необходимости собирает .wgt (ключ -Build или отсутствующий файл);
    3. подключается к ТВ через sdb, показывает список устройств;
    4. ОБНОВЛЯЕТ .wgt через tizen install поверх установленного: данные
       приложения (localStorage: токен, адрес сервера, настройки, позиции
       просмотра) сохраняются. Ключ -Clean сначала удаляет приложение целиком
       (tizen uninstall) — ВНИМАНИЕ: вместе с ним сносятся токен и настройки,
       и приложение после установки упрётся в 401, пока токен не введут заново;
    5. запускает приложение на ТВ и сообщает, как смотреть логи.

  Примеры:
    .\tools\deploy.ps1                # поставить уже собранный .wgt
    .\tools\deploy.ps1 -Build         # собрать и поставить
    .\tools\deploy.ps1 -Build -Version 0.5.0
    .\tools\deploy.ps1 -Build -Clean  # с нуля, со сносом данных приложения на ТВ
#>
[CmdletBinding()]
param(
    [switch]$Build,
    [string]$Version = '0.4.2',
    [string]$WgtPath,
    [switch]$NoRun,
    [switch]$AllowStale,
    [switch]$Clean,
    # Пробрасываются в build-client.ps1 (варианты для подбора на ТВ, docs/07 §2.1):
    [switch]$NoAvObject,
    [switch]$LegacyVideoVisibility
)

$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$env:PATH = 'C:\tizen-studio\tools\ide\bin;C:\tizen-studio\tools;' + $env:PATH

$repoRoot = Split-Path -Parent $PSScriptRoot
$envFile = Join-Path $PSScriptRoot 'tv.env'
$defaultWgt = Join-Path $repoRoot 'client\dist\orc-tv.wgt'

function Read-TvEnv {
    param([string]$Path)
    $values = @{}
    if (-not (Test-Path -LiteralPath $Path)) { return $values }
    foreach ($line in Get-Content -LiteralPath $Path -Encoding UTF8) {
        $trimmed = $line.Trim()
        if ($trimmed.Length -eq 0 -or $trimmed.StartsWith('#')) { continue }
        $idx = $trimmed.IndexOf('=')
        if ($idx -lt 1) { continue }
        $values[$trimmed.Substring(0, $idx).Trim()] = $trimmed.Substring($idx + 1).Trim()
    }
    return $values
}

$tvEnv = Read-TvEnv -Path $envFile
$tvIp = $tvEnv['TV_IP']
if (-not $tvIp) {
    throw "В tools\tv.env не задан TV_IP. Скопируйте tools\tv.env.example в tools\tv.env и укажите адрес телевизора (docs\10 §1)."
}
$sdbPort = $tvEnv['SDB_PORT']
if (-not $sdbPort) { $sdbPort = '26101' }
# Идентификаторы приложения берём из client\config.xml — единственного источника
# правды: .wgt содержит именно его, и запускать надо ровно то приложение, которое
# установлено. Раньше здесь были зашитые значения по умолчанию, не совпадавшие
# с config.xml: tizen run запускал несуществующее приложение, установка «проходила»,
# а ТВ показывал чёрный экран.
$configPath = Join-Path $repoRoot 'client\config.xml'
$configText = ''
if (Test-Path -LiteralPath $configPath) {
    $configText = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8
}
$appId = $tvEnv['TV_APP_ID']
$package = $tvEnv['TV_PACKAGE']
if (((-not $appId) -or (-not $package)) -and $configText) {
    $appMatch = [regex]::Match($configText, '<tizen:application\s+id="([^"]+)"\s+package="([^"]+)"')
    if ($appMatch.Success) {
        if (-not $appId) { $appId = $appMatch.Groups[1].Value }
        if (-not $package) { $package = $appMatch.Groups[2].Value }
    }
}
if (-not $appId -or -not $package) {
    throw "Не удалось определить id приложения: задайте TV_APP_ID и TV_PACKAGE в tools\tv.env или проверьте client\config.xml (там должен быть <tizen:application id=\"...\" package=\"...\"/>)."
}
if ($configText -and $configText -notmatch 'tizen:profile\s+name="tv-samsung"') {
    Write-Warning 'В client\config.xml нет <tizen:profile name="tv-samsung"/> — Samsung TV может не запустить приложение (чёрный экран).'
}

if (-not $WgtPath) { $WgtPath = $defaultWgt }

if (-not (Get-Command sdb -ErrorAction SilentlyContinue)) {
    throw 'Не найдена команда sdb. Установите Tizen Studio CLI и добавьте tools\ide\bin в PATH (docs\10 §1).'
}

if ($Build -or -not (Test-Path -LiteralPath $WgtPath)) {
    $buildScript = Join-Path $PSScriptRoot 'build-client.ps1'
    Write-Output 'Собираю клиент...'
    $buildArgs = @{ Version = $Version }
    if ($NoAvObject) { $buildArgs['NoAvObject'] = $true }
    if ($LegacyVideoVisibility) { $buildArgs['LegacyVideoVisibility'] = $true }
    & $buildScript @buildArgs
    if ($LASTEXITCODE -ne 0) { throw 'Сборка клиента не удалась.' }
}
if (-not (Test-Path -LiteralPath $WgtPath)) {
    throw "Нет файла $WgtPath — сначала соберите клиент: .\tools\build-client.ps1"
}

# Защита от «поставил, а ничего не изменилось»: если .wgt старше исходников клиента,
# на ТВ уедет старый код, и правки выглядят как «не помогло» (docs/10 §13).
if (-not $AllowStale) {
    $wgtTime = (Get-Item -LiteralPath $WgtPath).LastWriteTime
    $newest = Get-ChildItem -LiteralPath (Join-Path $repoRoot 'client') -Recurse -File -Include *.js, *.css, *.html, *.xml -ErrorAction SilentlyContinue |
        Where-Object { $_.FullName -notmatch '[\\/]dist[\\/]' -and $_.FullName -notmatch '[\\/]node_modules[\\/]' } |
        Sort-Object LastWriteTime -Descending | Select-Object -First 1
    if ($newest -and $newest.LastWriteTime -gt $wgtTime) {
        throw ("Пакет $WgtPath старше исходников (самый свежий: " + $newest.Name + ", " + $newest.LastWriteTime +
               "). На ТВ уедет старый код. Соберите заново: .\tools\deploy.ps1 -Build  (или -AllowStale, если так и надо).")
    }
}

$target = $tvIp + ':' + $sdbPort

Write-Output "== установка на ТВ $tvIp =="
& sdb connect $target
if ($LASTEXITCODE -ne 0) {
    throw "sdb не подключился к $target. Проверьте: Dev Mode включён, ТВ и ПК в одной сети (docs\10 §12)."
}
# Выбор целевого устройства. Было: перебор `sdb devices` с `break` на первом
# совпадении — при двух подключённых ТВ (или эмуляторе рядом) пакет уезжал на
# ПЕРВОЕ устройство из списка, то есть на чужой экран, и «деплой прошёл» было
# неправдой. Теперь допустимо только устройство с адресом нашей ТВ; при
# нескольких совпадениях (несколько портов одного адреса) берём точное
# совпадение с $target, иначе честно отказываемся угадывать.
$devs = & sdb devices 2>$null
$sdbDevices = @()
foreach ($line in $devs) {
    $trimmed = "$line".Trim()
    if ($trimmed -match '^(\S+)\s+device\b') { $sdbDevices += $Matches[1] }
}
if ($sdbDevices.Count -eq 0) {
    throw ("sdb не видит ни одного устройства. Dev Mode включён? ТВ и ПК в одной сети? " +
           "Подключитесь вручную: sdb connect $target (docs\10 §12).")
}
$onOurTv = @($sdbDevices | Where-Object { $_ -eq $target -or $_ -eq $tvIp -or $_.StartsWith($tvIp + ':') })
if ($onOurTv.Count -eq 0) {
    throw ("sdb видит устройства (" + ($sdbDevices -join ', ') + "), но среди них нет ТВ $tvIp. " +
           "Проверьте TV_IP в tools\tv.env и отключите лишние: sdb disconnect.")
}
$devTarget = $onOurTv | Where-Object { $_ -eq $target } | Select-Object -First 1
if (-not $devTarget) {
    if ($onOurTv.Count -gt 1) {
        throw ("К адресу $tvIp подключено несколько устройств (" + ($onOurTv -join ', ') +
               "). Установка неоднозначна: оставьте одно (sdb disconnect <адрес>) " +
               "или задайте нужный порт в SDB_PORT (tools\tv.env).")
    }
    $devTarget = $onOurTv[0]
}
Write-Output "Цель sdb: $target, цель tizen: $devTarget"

$tizen = Get-Command tizen -ErrorAction SilentlyContinue
if ($tizen) {
    if ($Clean) {
        Write-Warning ("Ключ -Clean: удаляю приложение $package ЦЕЛИКОМ вместе с данными (токен, настройки, " +
            "позиции просмотра на ТВ пропадут — токен придётся ввести заново в Настройки → Сервер).")
        & tizen uninstall -p $package -t $devTarget *>&1 | Out-Null
    } else {
        # Раньше здесь стоял безусловный tizen uninstall: каждое обновление
        # сносило localStorage, и после деплоя приложение оставалось без токена
        # (401 на все запросы, пустая «Главная») — выглядело как «обновление
        # не помогло/сломало всё» (ревью 25.10.2026). tizen install обновляет
        # пакет поверх установленного и данные не трогает.
        Write-Output "Обновляю пакет поверх установленного (данные приложения сохраняются; -Clean — установка с нуля)"
    }
    & tizen install -n $WgtPath -t $devTarget
    if ($LASTEXITCODE -ne 0) {
        throw 'tizen install завершился с ошибкой — смотрите вывод выше (подпись, версия, Dev Mode). Если ТВ ругается на версию/подпись уже установленного пакета — повторите с -Clean.'
    }
} else {
    Write-Warning 'tizen CLI не найден — ставлю через sdb install.'
    & sdb -s $target install $WgtPath
    if ($LASTEXITCODE -ne 0) { throw 'sdb install завершился с ошибкой.' }
}

$runFailed = $false
if (-not $NoRun) {
    Write-Output "Запускаю $appId"
    if ($tizen) {
        # tizen run принимает ИДЕНТИФИКАТОР ПРИЛОЖЕНИЯ (package.App), а не пакет.
        & tizen run -p $appId -t $devTarget
        if ($LASTEXITCODE -ne 0) { $runFailed = $true }
    } else {
        & sdb -s $target shell 0 app_launcher -s $appId
        if ($LASTEXITCODE -ne 0) { $runFailed = $true }
    }
    # Проверяем, что приложение действительно запустилось: «установилось» и
    # «показывает картинку» — разные вещи (чёрный экран после установки).
    Start-Sleep -Seconds 5
    $running = & sdb -s $target shell 0 vd_applist 2>$null | Select-String -SimpleMatch $appId
    if (-not $running) { $runFailed = $true }
    if ($runFailed) {
        Write-Warning ("Приложение $appId установлено, но не запустилось. Проверьте: Dev Mode, подпись сертификатом, " +
                       "id в config.xml совпадает с $appId. Логи: sdb -s $target dlog -a $appId")
    } else {
        Write-Output "Приложение запущено: $appId"
    }
}

Write-Output 'Готово. Полезное:'
Write-Output ("  логи приложения: sdb -s " + $target + " dlog -a " + $appId)
Write-Output ("  список приложений: sdb -s " + $target + " shell 0 vd_applist")
Write-Output '  диагностика сети: .\tools\net-check.ps1'
Write-Output '  что клиент сам о себе сообщил на ПК: .\tools\diagnose.ps1 (раздел 5) или панель orc → «Клиент ТВ»'
Write-Output '  если на ТВ только экран запуска/спиннер: там же, в разделе 5, будет причина с телевизора (GET /api/v1/client-log)'
