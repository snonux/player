import 'dart:async';
import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:player_android/api/player_api_client.dart';
import 'package:player_android/providers/api_client_provider.dart';
import 'package:player_android/widgets/playlist_import_dialog.dart';

class _ImportClient extends PlayerApiClient {
  _ImportClient() : super(dio: Dio());
  final calls = <Map<String, dynamic>>[];
  bool fail = false;
  DioException? serverError;
  Completer<Map<String, dynamic>>? pending;
  @override
  Future<Map<String, dynamic>> importPlaylist(Map<String, dynamic> body) async {
    calls.add(body);
    if (fail) throw StateError('offline');
    if (serverError != null) throw serverError!;
    if (pending != null) return pending!.future;
    return {
      'name': '旅',
      'available': 3,
      'unavailable': 2,
      'rejected': 1,
      'unavailable_lines': [5, 6],
      'fingerprint': 'reviewed'
    };
  }
}

DioException _httpError(int status, Map<String, dynamic> data) {
  final request = RequestOptions(path: '/api/v1/playlists/import');
  return DioException(
      requestOptions: request,
      type: DioExceptionType.badResponse,
      response:
          Response(requestOptions: request, statusCode: status, data: data));
}

const _ambiguous =
    'This playlist file exists in more than one music library you can access. Choose the library to import it from.';

void main() {
  Future<void> mount(WidgetTester t, _ImportClient api) async {
    await t.pumpWidget(ProviderScope(
        overrides: [apiClientProvider.overrideWithValue(api)],
        child: MaterialApp(
            home: Builder(
                builder: (context) => Scaffold(
                    body: TextButton(
                        onPressed: () => showDialog<String>(
                            context: context,
                            builder: (_) => const PlaylistImportDialog()),
                        child: const Text('Import')))))));
    await t.tap(find.text('Import'));
    await t.pumpAndSettle();
  }

  testWidgets(
      'source preview shows unavailable feedback and confirms exact base and follow mode',
      (t) async {
    final api = _ImportClient();
    await mount(t, api);
    await t.enterText(find.byType(TextField), 'Music/lists/旅.m3u8');
    await t.tap(find.byType(Switch));
    await t.pumpAndSettle();
    await t.tap(find.text('Preview import'));
    await t.pumpAndSettle();
    expect(find.text('3 songs · 2 unavailable · 1 unsafe entries skipped.'),
        findsOneWidget);
    expect(
        find.textContaining('Unavailable source lines: 5, 6'), findsOneWidget);
    await t.ensureVisible(find.text('Import and follow'));
    await t.tap(find.text('Import and follow'));
    await t.pumpAndSettle();
    expect(api.calls.last, {
      'path': 'Music/lists/旅.m3u8',
      'base': 'folder',
      'follow': true,
      'preview': false,
      'fingerprint': 'reviewed'
    });
    await t.enterText(find.byType(TextField), 'Music/new.m3u8');
    await t.pumpAndSettle();
    expect(find.text('Preview import'), findsOneWidget);
    expect(find.text('旅'), findsNothing);
  });
  testWidgets(
      'failed import retains source and dismissed preview cannot reopen dialog',
      (t) async {
    final api = _ImportClient()..fail = true;
    await mount(t, api);
    await t.enterText(find.byType(TextField), 'Music/retry.m3u');
    await t.tap(find.text('Preview import'));
    await t.pumpAndSettle();
    expect(find.textContaining('Could not import playlist.'), findsOneWidget);
    expect(find.text('Music/retry.m3u'), findsOneWidget);
    api.fail = false;
    api.pending = Completer();
    await t.tap(find.text('Preview import'));
    await t.pump();
    await t.tap(find.text('Cancel'));
    await t.pumpAndSettle();
    api.pending!.complete({
      'name': 'Late',
      'available': 0,
      'unavailable': 0,
      'rejected': 0,
      'unavailable_lines': [],
      'fingerprint': 'late'
    });
    await t.pumpAndSettle();
    expect(find.byType(AlertDialog), findsNothing);
    expect(t.takeException(), isNull);
  });

  // qw4: a path held by two libraries answers 409 with those libraries; the
  // dialog offers them, keeps the server's text and retries with library_id.
  testWidgets('ambiguous source offers its libraries and sends library_id',
      (t) async {
    final api = _ImportClient()
      ..serverError = _httpError(409, {
        'error': _ambiguous,
        'libraries': [
          {'id': 1, 'name': 'Main'},
          {'id': 4, 'name': 'Archive'}
        ]
      });
    await mount(t, api);
    await t.enterText(find.byType(TextField), 'Music/list.m3u8');
    await t.tap(find.text('Preview import'));
    await t.pumpAndSettle();
    expect(api.calls.single.containsKey('library_id'), isFalse);
    expect(find.text(_ambiguous), findsOneWidget);
    expect(find.text('Music library'), findsOneWidget);
    expect(t.widget<FilledButton>(find.byType(FilledButton)).onPressed, isNull,
        reason: 'a library must be chosen before retrying');
    api.serverError = null;
    expect(find.text('Choose a library'), findsOneWidget);
    await t.tap(find.byType(DropdownButtonFormField<int>));
    await t.pumpAndSettle();
    await t.tap(find.text('Archive').last);
    await t.pumpAndSettle();
    await t.tap(find.text('Preview import'));
    await t.pumpAndSettle();
    expect(api.calls.last['library_id'], 4);
    expect(api.calls.last['preview'], isTrue);
    await t.ensureVisible(find.text('Import playlist'));
    await t.tap(find.text('Import playlist'));
    await t.pumpAndSettle();
    expect(api.calls.last['library_id'], 4);
    expect(api.calls.last['fingerprint'], 'reviewed');
    await t.enterText(find.byType(TextField), 'Music/other.m3u8');
    await t.pumpAndSettle();
    expect(find.text('Music library'), findsNothing,
        reason: 'a new path drops the previous library choice');
    await t.tap(find.text('Preview import'));
    await t.pumpAndSettle();
    expect(api.calls.last.containsKey('library_id'), isFalse);
  });

  testWidgets('server error text is shown instead of a generic status line',
      (t) async {
    final api = _ImportClient()
      ..serverError = _httpError(400, {'error': 'Source unavailable.'});
    await mount(t, api);
    await t.enterText(find.byType(TextField), 'Music/missing.m3u8');
    await t.tap(find.text('Preview import'));
    await t.pumpAndSettle();
    expect(find.text('Source unavailable.'), findsOneWidget);
    expect(find.textContaining('Server error'), findsNothing);
  });
}
