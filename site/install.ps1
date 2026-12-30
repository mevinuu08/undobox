# Installs or updates UndoBox on Windows, for you only (no administrator).
#   irm https://mevinuu08.github.io/undobox/install.ps1 | iex
# It gets the newest version from GitHub, checks that the file is complete and
# unchanged, and puts it in place. Your saved copies and settings stay.
& {
  $ErrorActionPreference = 'Stop'
  $ProgressPreference = 'SilentlyContinue' # the progress bar makes downloads very slow
  [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
  $repo = 'https://github.com/mevinuu08/undobox/releases'
  $tmp = Join-Path ([IO.Path]::GetTempPath()) ('undobox-' + [guid]::NewGuid())
  try {
    $r = [Net.WebRequest]::Create("$repo/latest").GetResponse()
    $version = ($r.ResponseUri.AbsolutePath -split '/v')[-1]
    $r.Close()
    if ($version -notmatch '^\d+\.\d+\.\d+$') { throw 'the newest version could not be found' }
    $name = "undobox-$version-windows-x64"
    New-Item -ItemType Directory $tmp | Out-Null
    Write-Host "Getting UndoBox $version..."
    foreach ($f in "$name.zip", 'SHA256SUMS.txt') { Invoke-WebRequest -UseBasicParsing "$repo/download/v$version/$f" -OutFile (Join-Path $tmp $f) }
    $line = Get-Content (Join-Path $tmp 'SHA256SUMS.txt') | Where-Object { ($_ -split '\s+\*?')[1] -eq "$name.zip" }
    if (-not $line -or ($line -split '\s+')[0] -ne (Get-FileHash (Join-Path $tmp "$name.zip") -Algorithm SHA256).Hash) { throw 'the downloaded file is damaged, please try again' }
    Expand-Archive (Join-Path $tmp "$name.zip") $tmp

    # A program that is running can be renamed, but not overwritten. So the old
    # files step aside, and are deleted the next time if they are still in use.
    $dir = Join-Path $env:LOCALAPPDATA 'Programs\UndoBox'
    New-Item -ItemType Directory -Force $dir | Out-Null
    Get-ChildItem $dir -Filter '*.old-*' | Remove-Item -Force -ErrorAction SilentlyContinue
    foreach ($f in Get-ChildItem (Join-Path $tmp $name)) {
      $to = Join-Path $dir $f.Name
      if (Test-Path $to) { Rename-Item $to ($f.Name + '.old-' + [guid]::NewGuid().ToString('N')) }
      Copy-Item $f.FullName $to
    }
    Get-ChildItem $dir -Filter '*.old-*' | Remove-Item -Force -ErrorAction SilentlyContinue

    $link = (New-Object -ComObject WScript.Shell).CreateShortcut((Join-Path ([Environment]::GetFolderPath('Programs')) 'UndoBox.lnk'))
    $link.TargetPath = Join-Path $dir 'UndoBoxApp.exe'
    $link.WorkingDirectory = $dir
    $link.Save()

    # Add the folder to your PATH without expanding what others put there.
    $key = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment')
    $path = [string]$key.GetValue('Path', '', 'DoNotExpandEnvironmentNames')
    if (($path -split ';') -notcontains $dir) {
      $key.SetValue('Path', ($path.TrimEnd(';') + ';' + $dir).TrimStart(';'), 'ExpandString')
      # Setting any variable this way also tells Windows that the PATH changed.
      [Environment]::SetEnvironmentVariable('UNDOBOX_SETUP', $null, 'User')
    }
    $key.Close()
    if (($env:Path -split ';') -notcontains $dir) { $env:Path += ";$dir" }
    Write-Host "UndoBox $version is installed. Open it from the Start menu, or type: undobox"
  } catch {
    Write-Host "UndoBox was not installed: $($_.Exception.Message)" -ForegroundColor Red
  } finally {
    Remove-Item $tmp -Recurse -Force -ErrorAction SilentlyContinue
  }
}
