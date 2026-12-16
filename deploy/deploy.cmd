@echo off
rem Выкладка на стенд из PowerShell или cmd:
rem   .\deploy\deploy.cmd
rem   .\deploy\deploy.cmd --skip-tests
rem   .\deploy\deploy.cmd --dry-run
set "KARAOKE_SCRIPT=deploy.sh"
"%~dp0_run.cmd" %*
