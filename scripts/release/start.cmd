@echo off
pushd "%~dp0" || exit /b 1
.\file-preview.exe %*
set "exitcode=%errorlevel%"
popd
if not "%exitcode%"=="0" pause
exit /b %exitcode%
