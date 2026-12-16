@echo off
rem Разовая настройка сервера стенда из PowerShell или cmd:
rem   .\deploy\bootstrap.cmd
rem   .\deploy\bootstrap.cmd --base-only
rem   .\deploy\bootstrap.cmd --rebuild-base
set "KARAOKE_SCRIPT=bootstrap.sh"
"%~dp0_run.cmd" %*
