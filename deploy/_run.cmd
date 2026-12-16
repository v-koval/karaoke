@echo off
rem Общая обёртка: находит bash из Git for Windows и запускает скрипт деплоя,
rem имя которого вызывающий передал в KARAOKE_SCRIPT. Отдельно не вызывается —
rem используется deploy.cmd, rollback.cmd и bootstrap.cmd.
rem
rem Зачем обёртка: скрипты деплоя написаны на bash (на сервере всё равно bash),
rem а в PowerShell и cmd пришлось бы каждый раз указывать путь к bash.exe.
rem
rem Имя скрипта передаётся переменной, а не аргументом: shift в cmd сдвигает и
rem %0, и после него %~dp0 указывал бы уже не на каталог этого файла.

setlocal

if "%KARAOKE_SCRIPT%"=="" (
    echo ОШИБКА: _run.cmd не вызывается напрямую, используйте deploy.cmd, rollback.cmd или bootstrap.cmd 1>&2
    exit /b 2
)

set "BASH="
if exist "%ProgramFiles%\Git\bin\bash.exe" set "BASH=%ProgramFiles%\Git\bin\bash.exe"
if not defined BASH if exist "%ProgramFiles(x86)%\Git\bin\bash.exe" set "BASH=%ProgramFiles(x86)%\Git\bin\bash.exe"
if not defined BASH if exist "%LOCALAPPDATA%\Programs\Git\bin\bash.exe" set "BASH=%LOCALAPPDATA%\Programs\Git\bin\bash.exe"
rem where bash.exe может найти bash из WSL (C:\Windows\System32\bash.exe): он
rem запустил бы скрипт в другом окружении, без go.exe и npm. Такой пропускается.
if not defined BASH for /f "delims=" %%B in ('where bash.exe 2^>nul ^| findstr /v /i "\Windows\System32\\"') do if not defined BASH set "BASH=%%B"

if not defined BASH (
    echo ОШИБКА: не найден bash.exe из Git for Windows. 1>&2
    echo Установите Git for Windows: https://git-scm.com/download/win 1>&2
    exit /b 3
)

rem MSYS_NO_PATHCONV здесь НЕ выставляется намеренно: go.exe и git.exe —
rem программы Windows, и путь вида /tmp/tmp.XXXX/payload им надо передавать в
rem виде C:\...; без подмены go складывает бинарник мимо каталога сборки. Пути
rem на сервере от подмены защищены иначе: они уезжают внутри строк скрипта.

cd /d "%~dp0"
"%BASH%" "./%KARAOKE_SCRIPT%" %*
exit /b %ERRORLEVEL%
