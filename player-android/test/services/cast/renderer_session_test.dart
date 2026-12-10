import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:dio/dio.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:player_android/api/player_api_client.dart';
import 'package:player_android/services/cast/cast_device.dart';
import 'package:player_android/services/cast/cast_session.dart';
import 'package:player_android/services/cast/renderer_session.dart';

class _Server implements HttpClientAdapter {
  final commands = <Map<String, dynamic>>[];
  Completer<void>? loadGate;
  var state = 'PLAYING';
  var position = 98;
  // When non-null, status answers carry this `stale` flag.
  bool? stale;
  // When set, a load answers with this HTTP status and server error text.
  int? loadStatus;
  String loadError = '';
  @override
  Future<ResponseBody> fetch(RequestOptions options,
      Stream<Uint8List>? requestStream, Future<void>? cancelFuture) async {
    final command = Map<String, dynamic>.from(options.data as Map);
    commands.add(command);
    if (command['action'] == 'load') await loadGate?.future;
    if (command['action'] == 'load' && loadStatus != null) {
      return ResponseBody.fromString(
          jsonEncode({'error': loadError}), loadStatus!,
          headers: {
            Headers.contentTypeHeader: ['application/json']
          });
    }
    final result = command['action'] == 'status'
        ? {
            'state': state,
            'position': position,
            'duration': 100,
            if (stale != null) 'stale': stale,
          }
        : {'state': 'PLAYING', 'duration': 100};
    return ResponseBody.fromString(jsonEncode(result), 200, headers: {
      Headers.contentTypeHeader: ['application/json']
    });
  }

  @override
  void close({bool force = false}) {}
}

void main() {
  test(
      'Stop during pending renderer load carries newer revision and prevents polling restart',
      () async {
    final server = _Server()..loadGate = Completer<void>();
    final dio = Dio(BaseOptions(baseUrl: 'http://player.test'))
      ..httpClientAdapter = server;
    final session = RendererSession(
        const CastDevice(
            id: 'opaque', name: 'Kitchen', host: '', port: 0, isRenderer: true),
        PlayerApiClient(dio: dio));
    final loading = session.load(CastMedia(
        mediaId: 5,
        url: Uri.parse('http://player.test/cast/T/stream'),
        contentType: 'audio/mpeg',
        title: 'Song'));
    await Future<void>.delayed(Duration.zero);
    await session.stop();
    server.loadGate!.complete();
    await loading;
    expect(
        server.commands.map((command) => command['action']), ['load', 'stop']);
    expect(server.commands.last['revision'],
        greaterThan(server.commands.first['revision'] as int));
    await session.closed;
  });

  test(
      'renderer sends IDs through server and detects end despite reset RelTime',
      () async {
    final server = _Server();
    final dio = Dio(BaseOptions(baseUrl: 'http://player.test'))
      ..httpClientAdapter = server;
    final api = PlayerApiClient(dio: dio);
    const device = CastDevice(
        id: 'opaque', name: 'Kitchen', host: '', port: 0, isRenderer: true);
    final session = RendererSession(device, api);
    await session.load(
        CastMedia(
            mediaId: 5,
            url: Uri.parse('http://player.test/cast/T/stream'),
            contentType: 'audio/mpeg',
            title: 'Song'),
        position: const Duration(seconds: 4));
    expect(
        {...server.commands.first}
          ..removeWhere((key, _) => key == 'session_id' || key == 'revision'),
        {
          'device_id': 'opaque',
          'action': 'load',
          'media_id': 5,
          'position': 4.0
        });
    expect(server.commands.first['session_id'],
        matches(RegExp(r'^[a-f0-9]{32}$')));
    expect(server.commands.first['revision'], 1);
    expect(session.lastStatus.playerState, CastPlayerState.playing);
    expect(session.position, const Duration(seconds: 98));
    server.state = 'STOPPED';
    server.position = 0;
    await session.seek(const Duration(seconds: 99));
    expect(session.lastStatus.finished, isTrue);
    await session.stop();
    await session.closed;
    expect(server.commands.last['action'], 'stop');
    expect(server.commands.last['revision'], 2);
    expect(server.commands.every((command) => !command.containsKey('url')),
        isTrue);
  });

  test('refused renderer load surfaces the server error text', () async {
    const text = 'Speaker playback is not set up: the server administrator '
        'must set PUBLIC_URL to the address speakers use to reach this server.';
    final server = _Server()
      ..loadStatus = 503
      ..loadError = text;
    final dio = Dio(BaseOptions(baseUrl: 'http://player.test'))
      ..httpClientAdapter = server;
    final session = RendererSession(
        const CastDevice(
            id: 'opaque', name: 'Kitchen', host: '', port: 0, isRenderer: true),
        PlayerApiClient(dio: dio));
    await expectLater(
        session.load(CastMedia(
            mediaId: 5,
            url: Uri.parse('http://player.test/cast/T/stream'),
            contentType: 'audio/mpeg',
            title: 'Song')),
        throwsA(isA<CastServerMessageException>()
            .having((e) => e.message, 'message', text)));
    await session.stop();
  });

  test('stale jukebox status keeps the last state and is flagged', () async {
    final server = _Server();
    final dio = Dio(BaseOptions(baseUrl: 'http://player.test'))
      ..httpClientAdapter = server;
    final session = RendererSession(
        const CastDevice(
            id: 'server-speakers',
            name: "This server's speakers",
            host: '',
            port: 0,
            isRenderer: true,
            isJukebox: true),
        PlayerApiClient(dio: dio));
    await session.load(CastMedia(
        mediaId: 5,
        url: Uri.parse('http://player.test/cast/T/stream'),
        contentType: 'audio/mpeg',
        title: 'Song'));
    // No `stale` field: a fresh answer.
    expect(session.lastStatus.stale, isFalse);
    server.stale = true;
    await session.seek(const Duration(seconds: 98));
    expect(session.lastStatus.stale, isTrue);
    expect(session.lastStatus.playerState, CastPlayerState.playing);
    expect(session.position, const Duration(seconds: 98));
    server.stale = false;
    await session.seek(const Duration(seconds: 98));
    expect(session.lastStatus.stale, isFalse);
    await session.stop();
  });

  // The jukebox engine reports a paused queue as `PAUSED`; DLNA renderers
  // report UPnP `PAUSED_PLAYBACK`. Both must read as paused, and neither may
  // carry an idle reason (a pause is not an end or a failure).
  for (final (pausedState, jukebox) in [
    ('PAUSED', true),
    ('PAUSED_PLAYBACK', false),
  ]) {
    test('$pausedState status maps to paused', () async {
      final server = _Server();
      final dio = Dio(BaseOptions(baseUrl: 'http://player.test'))
        ..httpClientAdapter = server;
      final session = RendererSession(
          CastDevice(
              id: jukebox ? 'server-speakers' : 'opaque',
              name: 'Speaker',
              host: '',
              port: 0,
              isRenderer: true,
              isJukebox: jukebox),
          PlayerApiClient(dio: dio));
      await session.load(CastMedia(
          mediaId: 5,
          url: Uri.parse('http://player.test/cast/T/stream'),
          contentType: 'audio/mpeg',
          title: 'Song'));
      server.state = pausedState;
      await session.pause();
      expect(session.lastStatus.playerState, CastPlayerState.paused);
      expect(session.lastStatus.idleReason, isNull);
      await session.stop();
    });
  }

  // Negative: a STOPPED jukebox is not paused; after playing it reads idle.
  test('STOPPED jukebox status stays idle, not paused', () async {
    final server = _Server()..position = 10;
    final dio = Dio(BaseOptions(baseUrl: 'http://player.test'))
      ..httpClientAdapter = server;
    final session = RendererSession(
        const CastDevice(
            id: 'server-speakers',
            name: 'Speaker',
            host: '',
            port: 0,
            isRenderer: true,
            isJukebox: true),
        PlayerApiClient(dio: dio));
    await session.load(CastMedia(
        mediaId: 5,
        url: Uri.parse('http://player.test/cast/T/stream'),
        contentType: 'audio/mpeg',
        title: 'Song'));
    server.state = 'STOPPED';
    await session.pause();
    expect(session.lastStatus.playerState, CastPlayerState.idle);
    await session.stop();
  });
}
