@echo off
rem Откат стенда из PowerShell или cmd:
rem   .\deploy\rollback.cmd --list
rem   .\deploy\rollback.cmd
rem   .\deploy\rollback.cmd <релиз>
set "KARAOKE_SCRIPT=rollback.sh"
"%~dp0_run.cmd" %*
