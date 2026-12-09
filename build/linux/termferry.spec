Name: termferry
Version: %{termferry_version}
Release: 1
Summary: Desktop SSH terminal and SFTP client
License: LicenseRef-TermFerry
URL: https://github.com/jaydenluo/TermFerry
Requires: gtk3, webkit2gtk4.1, xdg-utils
%global debug_package %{nil}

%description
TermFerry combines interactive SSH sessions, SFTP file management, and reusable
folder synchronization tasks in a desktop application.

%install
mkdir -p "%{buildroot}"
cp -a "%{termferry_payload}/usr" "%{buildroot}/"

%files
/usr/bin/termferry
/usr/share/applications/termferry.desktop
/usr/share/icons/hicolor/scalable/apps/termferry.svg
