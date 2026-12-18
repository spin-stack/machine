#!/usr/bin/perl
# SPDX-License-Identifier: Apache-2.0
#
# upatch-registry.pl ROOT PORT: the part of an OCI registry shirudo's bpm speaks, over the files
# below ROOT, on 127.0.0.1. The operator's guest publishes a upatch tree to it (shirudo-operator.sh)
# and the machine syncs from it (boot/testdata/shirudo-upgrade.sh). Perl, because the base image has
# it and no Python. One request a connection.
use strict;
use warnings;
use Digest::SHA qw(sha256_hex);
use File::Basename qw(dirname);
use File::Path qw(make_path);
use IO::Socket::INET;

my ($root, $port) = @ARGV;
my $listening = IO::Socket::INET->new(LocalAddr => '127.0.0.1', LocalPort => $port, Listen => 16, ReuseAddr => 1)
	or die "listening on $port: $@\n";
my %types = (manifests => 'application/vnd.oci.image.manifest.v1+json', blobs => 'application/octet-stream');

sub keep {
	my ($path, $body) = @_;
	make_path(dirname($path));
	open my $f, '>:raw', $path or die "$path: $!\n";
	print $f $body;
	close $f or die "$path: $!\n";
}

sub answer {
	my ($method, $path, $query, $body) = @_;
	return (400) if $path =~ /\.\./;
	return (200) if $path eq '/v2/';
	my ($repository, $kind, $reference) = $path =~ m{^/v2/(.+)/(manifests|blobs)/(.+)$} or return (404);
	if ($method eq 'POST') {
		return (202, '', "Location: /v2/$repository/blobs/uploads/1\r\n");
	}
	my $digest = 'sha256:' . sha256_hex($body);
	if ($method eq 'PUT') {
		if ($kind eq 'blobs') {
			$query =~ s/%3A/:/gi;
			return (400) if $query ne "digest=$digest";
		} else {
			keep("$root/$repository/manifests/$reference", $body);
		}
		keep("$root/$repository/$kind/$digest", $body);
		return (201, '', "Docker-Content-Digest: $digest\r\n");
	}
	open my $f, '<:raw', "$root/$repository/$kind/$reference" or return (404);
	local $/;
	return (200, scalar <$f>, "Content-Type: $types{$kind}\r\n");
}

while (my $client = $listening->accept) {
	binmode $client;
	my $request = <$client> // next;
	my ($method, $path, $query) = $request =~ m{^(\S+) ([^ ?]+)\??(\S*) } or next;
	my %headers;
	while (defined(my $line = <$client>)) {
		last if $line =~ /^\r?\n$/;
		$headers{lc $1} = $2 if $line =~ /^([^:]+):\s*(.*?)\r?\n$/;
	}
	print $client "HTTP/1.1 100 Continue\r\n\r\n" if ($headers{expect} // '') =~ /100-continue/i;
	my $body = '';
	read $client, $body, $headers{'content-length'} if $headers{'content-length'};
	my ($status, $said, $extra) = answer($method, $path, $query, $body);
	$said //= '';
	print $client "HTTP/1.1 $status -\r\nConnection: close\r\n", $extra // '', 'Content-Length: ', length $said, "\r\n\r\n";
	print $client $said unless $method eq 'HEAD';
	close $client;
}
