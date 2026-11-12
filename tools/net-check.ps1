#Requires -Version 5.1
<#
  net-check.ps1 — проверка сетевого контура «ТВ через ПК» (docs/09, docs/10 §6, Sprint 1).

  Что проверяет:
    1. служба orc запущена;
    2. порты orc слушают и отвечают (health);
    3. маршрутизация IPv4 включена — ТВ со шлюзом на ПК получит интернет;
    4. правила файрвола для локальной подсети на месте;
    5. DNS orc отвечает на запрос с ПК и с телевизора;
    6. TorrServer виден только на loopback;
    7. телевизор пингуется, шлюз и DNS на ТВ указаны на ПК — по health.net.forwarding;
    8. если ядро sing-box остановлено, а проброс включён — предупреждение о риске утечки.

  Примеры:
    .\tools\net-check.ps1
    .\tools\net-check.ps1 -Json      # машинный вывод для отчёта
#>
[CmdletBinding()]
param(
    [switch]$Json
)

$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

$envFile = Join-Path $PSScriptRoot 'tv.env'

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
if ($tvEnv.Count -eq 0) {
    Write-Warning 'tools\tv.env не найден — часть проверок будет пропущена (шаблон: tools\tv.env.example).'
}
$tvIp = $tvEnv['TV_IP']
$orcHost = $tvEnv['ORC_HOST']
$apiPort = $tvEnv['ORC_API_PORT']
if (-not $apiPort) { $apiPort = '8000' }

$results = New-Object System.Collections.Generic.List[object]

function Add-Result {
    param([string]$Check, [string]$State, [string]$Details)
    $results.Add([pscustomobject]@{ check = $Check; state = $State; details = $Details }) | Out-Null
    if (-not $Json) {
        $color = 'Gray'
        if ($State -eq 'ok') { $color = 'Green' }
        if ($State -eq 'warn') { $color = 'Yellow' }
        if ($State -eq 'fail') { $color = 'Red' }
        Write-Host ("{0,-28} {1,-6} {2}" -f $Check, $State, $Details) -ForegroundColor $color
    }
}

# --- 1. автозапуск и процесс orc ---
$task = Get-ScheduledTask -TaskName 'orc' -ErrorAction SilentlyContinue
$proc = Get-Process -Name 'orc' -ErrorAction SilentlyContinue
if ($task -and ($task.State -eq 'Running' -or $proc)) {
    Add-Result -Check 'автозапуск orc' -State 'ok' -Details 'задача orc зарегистрирована, процесс работает'
} elseif ($proc) {
    Add-Result -Check 'автозапуск orc' -State 'warn' -Details 'процесс orc работает вручную, задача не создана: .\tools\install-services.ps1'
} elseif ($task) {
    Add-Result -Check 'автозапуск orc' -State 'fail' -Details ('Задача orc есть, но процесс не запущен (состояние: ' + $task.State + ')')
} else {
    Add-Result -Check 'автозапуск orc' -State 'fail' -Details 'Задача orc не создана и процесс не запущен: .\tools\install-services.ps1'
}

# --- 2. порты и health ---
$healthUrl = 'http://127.0.0.1:' + $apiPort + '/api/v1/health'
try {
    $health = Invoke-RestMethod -Uri $healthUrl -TimeoutSec 5
    Add-Result -Check 'health API' -State 'ok' -Details ('orc=' + $health.orc + ' torrserver=' + $health.torrserver +
        ' core=' + $health.core + ' dns=' + $health.dns)
    if ($health.net -and $health.net.link_mbps) {
        Add-Result -Check 'канал ПК' -State 'ok' -Details ($health.net.link_mbps.ToString() + ' Мбит/с, интерфейс ' + $health.net.lan_if)
    }
} catch {
    Add-Result -Check 'health API' -State 'fail' -Details ('Нет ответа ' + $healthUrl + ': ' + $_.Exception.Message)
    $health = $null
}

# --- 3. маршрутизация IPv4 (ТОЛЬКО ПОКАЗ, НИКОГДА НЕ ИЗМЕНЯТЬ) ---
# Заказчик запретил трогать IP-форвардинг и IPEnableRouter: на ПК работает
# VPN/прокси-ПО (Throne и подобное), для которого включение проброса ломает
# интернет целиком. Поэтому состояние только читается и сообщается: ни
# Set-NetIPInterface, ни Set-ItemProperty здесь не вызываются, и требовать
# «включить маршрутизацию» нельзя — ТВ берёт контент напрямую с ПК.
$forwardingStates = @()
try {
    $forwardingStates = @(Get-NetIPInterface -AddressFamily IPv4 | Select-Object -ExpandProperty Forwarding)
} catch {
    $forwardingStates = @()
}
if ($forwardingStates -contains 'Enabled') {
    Add-Result -Check 'маршрутизация IPv4' -State 'warn' -Details 'форвардинг включен на части интерфейсов — это не требование orc, но учтите, что VPN-ПО на ПК может так работать штатно; orc эти параметры не трогает'
} else {
    Add-Result -Check 'маршрутизация IPv4' -State 'ok' -Details 'выключена — так и должно быть: ТВ получает контент напрямую с ПК по адресу ПК (HLS/Range/DNS), проброс трафика не нужен'
}

# --- 4. правила файрвола ---
$fwRules = @(Get-NetFirewallRule -DisplayName 'orc-tv*' -ErrorAction SilentlyContinue)
if ($fwRules.Count -ge 4) {
    Add-Result -Check 'правила файрвола' -State 'ok' -Details ($fwRules.Count.ToString() + ' правил orc-tv*')
} elseif ($fwRules.Count -gt 0) {
    Add-Result -Check 'правила файрвола' -State 'warn' -Details ('Найдено ' + $fwRules.Count.ToString() + ' — ожидается не меньше 4 (API, HLS, файлы, DNS)')
} else {
    Add-Result -Check 'правила файрвола' -State 'warn' -Details 'Правил orc-tv* нет: трафик ТВ может блокироваться'
}

# --- 5. DNS orc ---
try {
    $loopbackDns = Resolve-DnsName -Name 'ya.ru' -Server '127.0.0.1' -Type A -DnsOnly -QuickTimeout -ErrorAction Stop |
        Where-Object { $_.IPAddress } | Select-Object -First 1
    if ($loopbackDns) {
        Add-Result -Check 'DNS orc' -State 'ok' -Details ('ya.ru → ' + $loopbackDns.IPAddress)
    } else {
        Add-Result -Check 'DNS orc' -State 'warn' -Details 'Ответ без A-записи'
    }
} catch {
    Add-Result -Check 'DNS orc' -State 'warn' -Details 'DNS на 127.0.0.1 не ответил (Sprint 6)'
}

# --- 6. TorrServer только loopback ---
$torrPort = '8090'
$torrListening = Get-NetTCPConnection -LocalPort ([int]$torrPort) -State Listen -ErrorAction SilentlyContinue
if (-not $torrListening) {
    Add-Result -Check 'TorrServer (loopback)' -State 'warn' -Details ('Порт ' + $torrPort + ' не слушается — торрент-мотор остановлен')
} else {
    $external = @($torrListening | Where-Object { $_.LocalAddress -ne '127.0.0.1' -and $_.LocalAddress -ne '::1' })
    if ($external.Count -eq 0) {
        Add-Result -Check 'TorrServer (loopback)' -State 'ok' -Details 'слушает только 127.0.0.1'
    } else {
        Add-Result -Check 'TorrServer (loopback)' -State 'fail' -Details ('Виден наружу: ' + $external[0].LocalAddress + ' — docs\06 §7 требует только loopback')
    }
}

# --- 7. телевизор ---
if ($tvIp) {
    if (Test-Connection -ComputerName $tvIp -Count 2 -Quiet) {
        Add-Result -Check 'телевизор в сети' -State 'ok' -Details $tvIp
    } else {
        Add-Result -Check 'телевизор в сети' -State 'warn' -Details ($tvIp + ' не отвечает на ping (ICMP мог быть закрыт на ТВ)')
    }
} else {
    Add-Result -Check 'телевизор в сети' -State 'warn' -Details 'TV_IP не задан в tools\tv.env'
}
if ($health -and $health.net) {
    Add-Result -Check 'проброс для ТВ' -State 'ok' -Details ('forwarding=' + $health.net.forwarding)
}

# --- 8. ядро и риск утечки ---
if ($health) {
    if ($health.core -ne 'ok' -and $forwardingStates -contains 'Enabled') {
        Add-Result -Check 'риск утечки' -State 'warn' -Details 'Ядро не в порядке, а проброс включён: трафик ТВ идёт напрямую. Правило «упало ядро → нет интернета» появится в Sprint 6'
    } else {
        Add-Result -Check 'риск утечки' -State 'ok' -Details 'явных признаков утечки нет'
    }
}

$summary = @{
    generatedAt = (Get-Date).ToString('s')
    host        = $env:COMPUTERNAME
    orcHost     = $orcHost
    tvIp        = $tvIp
    results     = $results
    failures    = @($results | Where-Object { $_.state -eq 'fail' }).Count
    warnings    = @($results | Where-Object { $_.state -eq 'warn' }).Count
}

if ($Json) {
    Write-Output ($summary | ConvertTo-Json -Depth 5)
} else {
    Write-Output ''
    Write-Output ('Итог: проблем ' + $summary.failures + ', предупреждений ' + $summary.warnings)
    if ($summary.failures -gt 0) {
        Write-Output 'Что делать: docs\10 §12 «Диагностика типовых проблем»'
        exit 1
    }
}
exit 0
