import 'dart:convert';
import 'dart:io';

import 'package:chewie/chewie.dart';
import 'package:cookie_jar/cookie_jar.dart';
import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:integration_test/integration_test.dart';
import 'package:just_audio/just_audio.dart';
import 'package:player_android/api/dio_player_api_client.dart';
import 'package:player_android/api/dio_client.dart';
import 'package:player_android/providers/api_client_provider.dart';
import 'package:player_android/providers/audio_handler_provider.dart';
import 'package:player_android/screens/video_player_screen.dart';
import 'package:player_android/services/audio_handler.dart';
import 'package:player_android/services/playback_request.dart';

// Fullscreen crop-to-screen on a real native video texture. Run against a
// disposable testdata server (player-server/test/e2e-web/README.md), e.g.:
//   flutter test integration_test/video_crop_fullscreen_test.dart \
//     --dart-define=VIDEO_E2E_ORIGIN=http://10.0.2.2:18787 \
//     --dart-define=VIDEO_E2E_ID=10 \
//     --dart-define=username=e2e-admin --dart-define=password=...
// The test pauses for [_hold] in each state ("CROP-E2E: ..." log lines) so
// `adb exec-out screencap -p` can capture the letterboxed and cropped frames.
const _origin = String.fromEnvironment('VIDEO_E2E_ORIGIN',
    defaultValue: 'http://10.0.2.2:8080');
const _id = int.fromEnvironment('VIDEO_E2E_ID', defaultValue: 10);
const _hold = Duration(seconds: 6);

void main() {
  IntegrationTestWidgetsFlutterBinding.ensureInitialized();
  testWidgets('fullscreen crop-to-screen fills the display and resets on exit',
      (tester) async {
    final origin = Uri.parse(_origin);
    final http = HttpClient();
    final login = await http.postUrl(origin.resolve('/api/v1/auth/login'));
    login.headers.contentType = ContentType.json;
    login.write(jsonEncode({
      'username': const String.fromEnvironment('username'),
      'password': const String.fromEnvironment('password'),
    }));
    final response = await login.close();
    expect(response.statusCode, 200);
    final cookies = response.cookies;
    await response.drain<void>();
    http.close();
    final jar = CookieJar();
    await jar.saveFromResponse(origin, cookies);
    final dio = Dio(BaseOptions(baseUrl: _origin, headers: {
      'Cookie': cookies.map((c) => '${c.name}=${c.value}').join('; '),
    }));
    final api = DioPlayerApiClient(dio: dio);
    addTearDown(dio.close);
    final media = await api.getMedia(_id);
    await tester.pumpWidget(ProviderScope(
      overrides: [
        // The video screen shares the session with the audio handler that
        // the app normally creates through AudioService.init().
        audioHandlerProvider.overrideWith((ref) {
          final player = AudioPlayer();
          ref.onDispose(player.dispose);
          return PlayerAudioHandler(player);
        }),
        playerBaseUrlProvider.overrideWithValue(origin),
        apiClientProvider.overrideWithValue(api),
        cookieJarProvider.overrideWithValue(jar),
        credentialMutationQueueProvider.overrideWithValue(
            CredentialMutationQueue(credentialsEnabled: true)),
      ],
      child: MaterialApp(
          home: VideoPlayerScreen(
        mediaId: '$_id',
        request: ServerPlaybackRequest(
          mediaId: _id,
          serverOrigin: _origin,
          userId: 0,
          sourceUri: Uri.parse(api.playbackUrl(media)),
          title: media.fileName,
          startPosition: 0,
        ),
      )),
    ));
    final deadline = DateTime.now().add(const Duration(seconds: 60));
    while (find.byType(Chewie).evaluate().isEmpty &&
        DateTime.now().isBefore(deadline)) {
      await tester.pump(const Duration(milliseconds: 200));
    }
    final chewie = tester.widget<Chewie>(find.byType(Chewie)).controller;
    expect(chewie.videoPlayerController.value.isInitialized, isTrue);
    chewie.enterFullScreen();
    await tester.pumpAndSettle(const Duration(milliseconds: 100),
        EnginePhase.sendSemanticsUpdate, const Duration(seconds: 10));
    expect(chewie.isFullScreen, isTrue);

    final toggle = find.byKey(const Key('video_crop_toggle'));
    final overlay = find.byKey(const Key('video_crop_overlay'));
    debugPrint('CROP-E2E: letterboxed');
    await tester.pump(_hold);
    // The toggle appears on a touch and fades after 3 s, so tap it promptly.
    await tester.tapAt(tester.getCenter(find.byType(Scaffold).last));
    await tester.pump(const Duration(milliseconds: 400));
    expect(toggle.hitTestable(), findsOneWidget);
    expect(find.byTooltip('Crop to screen'), findsOneWidget);

    await tester.tap(toggle);
    await tester.pump(const Duration(milliseconds: 400));
    expect(overlay, findsOneWidget);
    debugPrint('CROP-E2E: cropped');
    await tester.pump(_hold);

    await tester.binding.handlePopRoute();
    await tester.pumpAndSettle(const Duration(milliseconds: 100),
        EnginePhase.sendSemanticsUpdate, const Duration(seconds: 10));
    expect(chewie.isFullScreen, isFalse);
    expect(overlay, findsNothing);
    chewie.enterFullScreen();
    await tester.pumpAndSettle(const Duration(milliseconds: 100),
        EnginePhase.sendSemanticsUpdate, const Duration(seconds: 10));
    expect(overlay, findsNothing,
        reason: 'a new fullscreen visit starts with the whole picture');
    await tester.tapAt(tester.getCenter(find.byType(Scaffold).last));
    await tester.pump(const Duration(milliseconds: 400));
    expect(find.byTooltip('Crop to screen'), findsOneWidget);
    debugPrint('CROP-E2E: reentered');
    await tester.pump(const Duration(seconds: 2));
    debugPrint('CROP-E2E: done');
  });
}
