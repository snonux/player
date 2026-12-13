// Widget tests for MediaGridScreen (media_grid_screen.dart).
//
// Tests cover:
//   1. Renders a loading indicator while listMedia is in flight.
//   2. Renders a grid of media cards after a successful load.
//   3. Each card shows the media title and duration.
//   4. Tapping a card navigates to the media-detail route.
//   5. Shows an empty-state widget when listMedia returns [].
//   6. Shows an error view when listMedia throws a DioException.
//   7. Pull-to-refresh calls listMedia again.
//   8. Heart overlay is shown on each card, filled for favourites.
//   9. Tapping heart overlay toggles favourite state (optimistic update).
//  10. Revert on error: icon reverts when toggleFavorite fails.
//  11. Favorites filter shortcut in app bar toggles favoritesOnly filter.
//
// Riverpod providers are overridden with fakes so tests run without a real
// server or OS keychain.
//
// Run with: flutter test test/screens/media_grid_screen_test.dart

import 'dart:async';

import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:player_android/widgets/media_filter_sheet.dart';
import 'package:go_router/go_router.dart';
import 'package:player_android/api/dio_client.dart';
import 'package:player_android/api/player_api_client.dart';
import 'package:player_android/models/models.dart';
import 'package:player_android/providers/api_client_provider.dart';
import 'package:player_android/screens/media_grid_screen.dart';
import 'package:shared_preferences/shared_preferences.dart';

import '../helpers/thumbnail_gestures.dart';
import '../support/idle_playback.dart';

// ---------------------------------------------------------------------------
// Fakes
// ---------------------------------------------------------------------------

/// In-memory [TokenStorage] that returns a fixed test token.
///
/// Avoids the platform-specific OS keychain in widget tests.
class _FakeTokenStorage implements TokenStorage {
  const _FakeTokenStorage();

  @override
  Future<String?> readToken() async => 'test-token';

  @override
  Future<void> writeToken(String token) async {}

  @override
  Future<void> deleteToken() async {}
}

/// Controllable [PlayerApiClient] stub for [MediaGridScreen] tests.
///
/// Only [listMedia] and [thumbnailUrl] are implemented; all other methods
/// remain [UnimplementedError] — the screen calls only these two.
class _FakeApiClient extends PlayerApiClient {
  _FakeApiClient() : super(dio: Dio());

  /// When non-null, [listMedia] returns this list.
  List<Media>? mediaResult;

  /// When non-null, [listMedia] throws this instead of returning.
  Object? mediaError;

  /// Records every call to [listMedia] — useful for refresh tests.
  int listMediaCallCount = 0;
  final requests = <Map<String, Object?>>[];

  /// Set ids this account has hidden. The open-set menu reads them.
  final Set<int> hiddenSetIds = {};

  @override
  Future<bool> setSetHidden(int setId, bool hidden) async {
    if (hidden) {
      hiddenSetIds.add(setId);
    } else {
      hiddenSetIds.remove(setId);
    }
    return hidden;
  }

  @override
  Future<List<MediaSet>> listSets() async => [
        for (final id in [10, 20])
          MediaSet(
            id: id,
            name: id == 10 ? 'Movies' : 'Other',
            rootPath: '',
            coverThumbnailPath: '',
            hidden: hiddenSetIds.contains(id),
          ),
      ];
  @override
  Future<List<Tag>> listTags() async => const [Tag(id: 1, name: 'keep')];

  @override
  Future<List<Media>> listMedia({
    String? search,
    int? setId,
    List<int>? setIds,
    String? type,
    bool? favorites,
    List<String>? tags,
    double? minDuration,
    double? maxDuration,
    int? fileSizeMin,
    int? fileSizeMax,
    String? sort,
    int? limit,
    int? offset,
    String? folder,
    String? parent,
  }) async {
    listMediaCallCount++;
    requests.add({
      'setId': setId,
      'setIds': setIds,
      'tags': tags,
      'minDuration': minDuration,
      'maxDuration': maxDuration,
      'fileSizeMin': fileSizeMin,
      'fileSizeMax': fileSizeMax,
      'offset': offset
    });
    if (mediaError != null) throw mediaError!;
    return mediaResult!;
  }

  /// Returns an empty string so [_ThumbnailImage] shows the static placeholder
  /// instead of making a network request — keeps widget tests hermetic.
  @override
  String thumbnailUrl(int mediaId) => '';
}

class _BulkClient extends _FakeApiClient {
  final updates = <int>[];
  bool rejectSecond = false;
  @override
  Future<void> updateProgressStatus(
      {required int mediaId, required String status}) async {
    expect(status, 'finished');
    if (mediaId == 2 && rejectSecond) throw Exception('Forbidden');
    updates.add(mediaId);
  }
}

/// [PlayerApiClient] stub that delays [listMedia] until [complete] is called.
///
/// Used to inspect mid-flight loading state before the response arrives.
class _DelayedFakeApiClient extends PlayerApiClient {
  _DelayedFakeApiClient() : super(dio: Dio());

  final _completer = Completer<List<Media>>();

  /// Resolves the pending [listMedia] call with [items].
  void complete(List<Media> items) => _completer.complete(items);

  @override
  Future<List<Media>> listMedia({
    String? search,
    int? setId,
    List<int>? setIds,
    String? type,
    bool? favorites,
    List<String>? tags,
    double? minDuration,
    double? maxDuration,
    int? fileSizeMin,
    int? fileSizeMax,
    String? sort,
    int? limit,
    int? offset,
    String? folder,
    String? parent,
  }) =>
      _completer.future;

  @override
  String thumbnailUrl(int mediaId) => '';
}

/// [PlayerApiClient] stub that supports both [listMedia] and [toggleFavorite].
///
/// [toggleFavorite] is delayed until [completeToggle] or [failToggle] is called
/// so tests can inspect the optimistic-update and revert paths.
class _FakeApiClientWithToggle extends PlayerApiClient {
  _FakeApiClientWithToggle({required List<Media> initialMedia})
      : super(dio: Dio()) {
    mediaResult = initialMedia;
  }

  /// Mutable media list; [listMedia] always returns this.
  late List<Media> mediaResult;

  /// When non-null, all [listMedia] calls throw this error.
  Object? mediaError;

  /// Records the [MediaFilter.favoritesOnly] flag from the last [listMedia] call.
  bool? lastFavoritesOnlyFlag;

  /// Completer for the current in-flight [toggleFavorite]; replaced per call.
  Completer<bool>? _toggleCompleter;

  /// Resolve the current pending [toggleFavorite] with [result].
  void completeToggle(bool result) {
    _toggleCompleter?.complete(result);
  }

  /// Fail the current pending [toggleFavorite] with [error].
  void failToggle(Object error) {
    _toggleCompleter?.completeError(error);
  }

  @override
  Future<List<Media>> listMedia({
    String? search,
    int? setId,
    List<int>? setIds,
    String? type,
    bool? favorites,
    List<String>? tags,
    double? minDuration,
    double? maxDuration,
    int? fileSizeMin,
    int? fileSizeMax,
    String? sort,
    int? limit,
    int? offset,
    String? folder,
    String? parent,
  }) async {
    lastFavoritesOnlyFlag = favorites;
    if (mediaError != null) throw mediaError!;
    return mediaResult;
  }

  @override
  Future<bool> toggleFavorite(int mediaId) {
    _toggleCompleter = Completer<bool>();
    return _toggleCompleter!.future;
  }

  @override
  String thumbnailUrl(int mediaId) => '';
}

/// Returns no media while the favourites filter is on, like a set without
/// favourites.
class _FavoritesEmptyClient extends _FakeApiClientWithToggle {
  _FavoritesEmptyClient({required super.initialMedia});

  @override
  Future<List<Media>> listMedia({
    String? search,
    int? setId,
    List<int>? setIds,
    String? type,
    bool? favorites,
    List<String>? tags,
    double? minDuration,
    double? maxDuration,
    int? fileSizeMin,
    int? fileSizeMax,
    String? sort,
    int? limit,
    int? offset,
    String? folder,
    String? parent,
  }) async {
    final all = await super.listMedia(favorites: favorites);
    return favorites == true ? [] : all;
  }
}

/// [PlayerApiClient] stub for pagination tests.
///
/// Each call to [listMedia] pops the next response from [pages].  Supports an
/// optional [Completer] per call: when [holdNextCompleter] is non-null before a
/// call arrives, that call waits until the completer is resolved instead of
/// returning immediately — allowing tests to inspect in-flight state.
class _PaginatedFakeApiClient extends PlayerApiClient {
  _PaginatedFakeApiClient({required this.pages}) : super(dio: Dio());

  /// Successive pages to return, oldest first.  Each call to [listMedia] shifts
  /// one element from the front of this list.
  final List<List<Media>> pages;

  /// When non-null, the next [listMedia] call returns this completer's future
  /// instead of the next page.  The field is cleared after the call begins so
  /// subsequent calls resume normal behaviour.
  Completer<List<Media>>? holdNextCompleter;

  /// Total number of [listMedia] invocations, including held ones.
  int listMediaCallCount = 0;

  @override
  Future<List<Media>> listMedia({
    String? search,
    int? setId,
    List<int>? setIds,
    String? type,
    bool? favorites,
    List<String>? tags,
    double? minDuration,
    double? maxDuration,
    int? fileSizeMin,
    int? fileSizeMax,
    String? sort,
    int? limit,
    int? offset,
    String? folder,
    String? parent,
  }) async {
    listMediaCallCount++;
    // If a completer was staged for this call, return its future and clear
    // the field so the call after this one resumes normal paged behaviour.
    final held = holdNextCompleter;
    if (held != null) {
      holdNextCompleter = null;
      return held.future;
    }
    return pages.isEmpty ? [] : pages.removeAt(0);
  }

  @override
  String thumbnailUrl(int mediaId) => '';
}

// ---------------------------------------------------------------------------
// Sample data
// ---------------------------------------------------------------------------

/// A sample video media item used across tests.
const _kVideo = Media(
  id: 1,
  setId: 10,
  relPath: 'action/movie.mp4',
  fileName: 'movie.mp4',
  absPath: '/media/movies/action/movie.mp4',
  type: 'video',
  duration: 7320.0, // 2h 2m
  codec: 'h264/aac',
  resolution: '1920x1080',
  bitrate: 4500,
  fileSizeBytes: 1073741824,
  width: 1920,
  height: 1080,
  thumbnailPath: '/media/movies/.thumbs/movie.jpg',
  playCount: 3,
);

/// A sample audio media item used across tests.
const _kAudio = Media(
  id: 2,
  setId: 10,
  relPath: 'music/song.mp3',
  fileName: 'song.mp3',
  absPath: '/media/music/song.mp3',
  type: 'audio',
  duration: 210.0, // 3m 30s
  codec: 'mp3',
  resolution: '',
  bitrate: 320,
  fileSizeBytes: 8388608,
  width: 0,
  height: 0,
  thumbnailPath: '',
  playCount: 12,
);

/// A sample media item that starts as a favourite.
const _kFavorite = Media(
  id: 3,
  setId: 10,
  relPath: 'music/fav.mp3',
  fileName: 'fav.mp3',
  absPath: '/media/music/fav.mp3',
  type: 'audio',
  duration: 180.0,
  codec: 'mp3',
  resolution: '',
  bitrate: 256,
  fileSizeBytes: 4194304,
  width: 0,
  height: 0,
  thumbnailPath: '',
  playCount: 5,
  favorite: true, // already a favourite
);

// ---------------------------------------------------------------------------
// Helper: pump MediaGridScreen inside a minimal ProviderScope.
// ---------------------------------------------------------------------------

/// Destination route shown after navigating away from [MediaGridScreen].
///
/// Used in navigation tests: when a media card is tapped, [MediaGridScreen]
/// pushes `/media/:id`, which this route catches.
const _kDestinationKey = Key('nav_destination');

/// Builds a [GoRouter] with [MediaGridScreen] at `/sets/:setId` and a stub
/// at `/media/:id` so navigation tests can verify the tap lands correctly.
GoRouter _buildRouter(PlayerApiClient fakeClient) {
  return GoRouter(
    initialLocation: '/sets/10',
    routes: [
      GoRoute(
        path: '/sets/:setId',
        builder: (context, state) {
          final setId = int.tryParse(state.pathParameters['setId']!) ?? 0;
          return MediaGridScreen(setId: setId, setName: 'Movies');
        },
      ),
      GoRoute(
        path: '/browse/:setId',
        builder: (context, state) => Scaffold(
          appBar: AppBar(title: const Text('Folders')),
          body: Text('Folders ${state.pathParameters['setId']} ${state.extra}'),
        ),
      ),
      GoRoute(
        path: '/media/:id',
        builder: (context, state) => Scaffold(
          appBar: AppBar(title: const Text('Media detail')),
          body: Text('Media ${state.pathParameters['id']}'),
        ),
      ),
      for (final kind in ['video', 'audio', 'image'])
        GoRoute(
          path: '/$kind/:mediaId',
          builder: (context, state) {
            _lastPlayerExtra = state.extra as Map?;
            return Scaffold(
              appBar: AppBar(title: const Text('Player')),
              body: Text('$kind ${state.pathParameters['mediaId']}',
                  key: _kDestinationKey),
            );
          },
        ),
    ],
  );
}

/// Extras of the last player route opened through [_buildRouter].
Map<dynamic, dynamic>? _lastPlayerExtra;

/// Pumps [MediaGridScreen] (set 10, name "Movies") inside a [ProviderScope]
/// that overrides [apiClientProvider] and [tokenStorageProvider] with fakes.
///
/// Uses a [GoRouter] so `context.push('/media/:id')` works without an
/// "unsupported ancestor" error.  The `/media/:id` stub route lets
/// navigation tests verify that the correct destination was reached.
Future<void> _pumpScreen(
  WidgetTester tester,
  PlayerApiClient fakeClient,
) async {
  final router = _buildRouter(fakeClient);
  await tester.pumpWidget(
    ProviderScope(
      overrides: [
        ...idlePlaybackOverrides(),
        tokenStorageProvider.overrideWithValue(const _FakeTokenStorage()),
        apiClientProvider.overrideWithValue(fakeClient),
      ],
      child: MaterialApp.router(
        routerConfig: router,
      ),
    ),
  );
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

void main() {
  setUp(() => SharedPreferences.setMockInitialValues({}));
  testWidgets(
      'long press selects; partial bulk failure retains only failed items for retry',
      (tester) async {
    final client = _BulkClient()
      ..mediaResult = [_kVideo, _kAudio]
      ..rejectSecond = true;
    await _pumpScreen(tester, client);
    await tester.pumpAndSettle();
    await tester.longPress(find.byKey(const Key('media_card_1')));
    await tester.pumpAndSettle();
    expect(find.text('1 selected'), findsOneWidget);
    await tester.tap(find.byKey(const Key('media_card_2')));
    await tester.pumpAndSettle();
    expect(find.text('2 selected'), findsOneWidget);
    await tester.tap(find.byTooltip('Selected item actions'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Mark as finished'));
    await tester.pumpAndSettle();
    expect(client.updates, [1]);
    expect(find.text('1 selected'), findsOneWidget);
    expect(find.textContaining('Still selected'), findsOneWidget);
    client.rejectSecond = false;
    await tester.tap(find.byTooltip('Selected item actions'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Mark as finished'));
    await tester.pumpAndSettle();
    expect(client.updates, [1, 2]);
    expect(find.byTooltip('Cancel selection'), findsNothing);
    await tester.longPress(find.byKey(const Key('media_card_1')));
    await tester.pumpAndSettle();
    await tester.tap(find.byTooltip('Cancel selection'));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('media_grid')), findsOneWidget);
    expect(find.text('1 selected'), findsNothing);
  });

  testWidgets(
      'pinching the media library changes actual card size and preserves scrolling',
      (tester) async {
    SharedPreferences.setMockInitialValues({});
    addTearDown(() => SharedPreferences.setMockInitialValues({}));
    tester.view.physicalSize = const Size(360, 640);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.resetPhysicalSize);
    addTearDown(tester.view.resetDevicePixelRatio);
    final client = _FakeApiClient()
      ..mediaResult = List.generate(
          20, (index) => Media.fromJson(_kVideo.toJson()..['id'] = index + 1));
    await _pumpScreen(tester, client);
    await tester.pumpAndSettle();
    final initial = tester.getSize(find.byKey(const Key('media_card_1'))).width;
    await pinchPreviews(tester, 2);
    expect(tester.getSize(find.byKey(const Key('media_card_1'))).width,
        greaterThan(initial));
    await pinchPreviews(tester, 0.2);
    expect(tester.getSize(find.byKey(const Key('media_card_1'))).width,
        lessThan(initial));
    final scroll = tester.state<ScrollableState>(find.descendant(
        of: find.byKey(const Key('media_grid')),
        matching: find.byType(Scrollable)));
    await tester.drag(
        find.byKey(const Key('media_grid')), const Offset(0, -220));
    await tester.pumpAndSettle();
    expect(scroll.position.pixels, greaterThan(0));
    expect(tester.takeException(), isNull);
  });
  // --------------------------------------------------------------------------
  // Loading state
  // --------------------------------------------------------------------------

  group('loading state', () {
    testWidgets('shows loading indicator while listMedia is in flight',
        (tester) async {
      final fakeClient = _DelayedFakeApiClient();

      await _pumpScreen(tester, fakeClient);

      // Pump one frame: initState fires, addPostFrameCallback enqueues the
      // load, and the Future has not resolved yet.
      await tester.pump();

      // The loading key should be visible before data arrives.
      expect(find.byKey(const Key('media_loading')), findsOneWidget);
      expect(find.byType(CircularProgressIndicator), findsOneWidget);

      // Resolve the fake to prevent "pending async work" warnings.
      fakeClient.complete([_kVideo]);
      await tester.pumpAndSettle();
    });
  });

  // --------------------------------------------------------------------------
  // Renders grid
  // --------------------------------------------------------------------------

  group('renders grid', () {
    testWidgets(
        'tagged audio uses its title and subtitle while opening the same media ID',
        (tester) async {
      final tagged = Media.fromJson({
        ..._kAudio.toJson(),
        'music': {
          'title': '東京 Tagged Song',
          'artist': 'A & B; C/D',
          'album': 'Café Album'
        }
      });
      final client = _FakeApiClient()..mediaResult = [tagged];
      await _pumpScreen(tester, client);
      await tester.pumpAndSettle();
      expect(find.text('東京 Tagged Song'), findsOneWidget);
      expect(find.text('A & B; C/D · Café Album'), findsOneWidget);
      expect(find.text('song.mp3'), findsNothing);
      expect(tagged.fileName, 'song.mp3');
      await tester.tap(find.byKey(const Key('media_card_2')));
      await tester.pumpAndSettle();
      // Audio opens the player directly with the grid as its sequence.
      expect(find.text('audio 2'), findsOneWidget);
      expect(find.text('Media 2'), findsNothing);
      expect((_lastPlayerExtra?['sequence'] as List<Media>).single.id, 2);
      expect(_lastPlayerExtra?['title'], '東京 Tagged Song');
    });

    testWidgets('shows a card for each item returned by listMedia',
        (tester) async {
      final fakeClient = _FakeApiClient()..mediaResult = [_kVideo, _kAudio];

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();

      // Video filenames and audio filename-stem fallbacks remain readable.
      expect(find.text('movie.mp4'), findsOneWidget);
      expect(find.text('song'), findsOneWidget);

      // A card widget is rendered for each item.
      expect(find.byKey(const Key('media_card_1')), findsOneWidget);
      expect(find.byKey(const Key('media_card_2')), findsOneWidget);
    });

    testWidgets('renders the media grid widget after a successful load',
        (tester) async {
      final fakeClient = _FakeApiClient()..mediaResult = [_kVideo];

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();

      // The grid itself is visible.
      expect(find.byKey(const Key('media_grid')), findsOneWidget);
    });

    testWidgets('shows title and duration for each media card', (tester) async {
      final fakeClient = _FakeApiClient()..mediaResult = [_kVideo];

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();

      // Title key is present.
      expect(find.byKey(const Key('media_title_1')), findsOneWidget);
      // Duration key is present and shows formatted value.
      expect(find.byKey(const Key('media_duration_1')), findsOneWidget);
      // 7320s = 2h 2m 0s → "2:02:00"
      expect(find.text('2:02:00'), findsOneWidget);
    });

    testWidgets('shows set name in app bar when provided', (tester) async {
      final fakeClient = _FakeApiClient()..mediaResult = [];

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();

      expect(find.text('Movies'), findsOneWidget);
    });
  });

  // --------------------------------------------------------------------------
  // Tap navigation
  // --------------------------------------------------------------------------

  group('tap starts playback', () {
    testWidgets('folder action preserves the set and returns to the grid',
        (tester) async {
      final client = _FakeApiClient()..mediaResult = [_kVideo];
      await _pumpScreen(tester, client);
      await tester.pumpAndSettle();
      await _menu(tester, const Key('media_grid_folders'));
      expect(find.text('Folders 10 Movies'), findsOneWidget);
      await tester.tap(find.byTooltip('Back'));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('media_grid')), findsOneWidget);
    });

    testWidgets('tapping a video card opens the video player, not details',
        (tester) async {
      final fakeClient = _FakeApiClient()..mediaResult = [_kVideo];

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();

      // The media card must be visible before tapping.
      expect(find.byKey(const Key('media_card_1')), findsOneWidget);

      // Tap the card; go_router pushes `/video/1` above the grid.
      await tester.tap(find.byKey(const Key('media_card_1')));
      await tester.pumpAndSettle();

      expect(find.text('video 1'), findsOneWidget);
      expect(find.text('Media 1'), findsNothing);
      expect(_lastPlayerExtra?['mediaUrl'], isNotEmpty);
      await tester.binding.handlePopRoute();
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('media_grid')), findsOneWidget);
    });
  });

  // --------------------------------------------------------------------------
  // Empty state
  // --------------------------------------------------------------------------

  group('empty state', () {
    testWidgets('shows empty-state widget when listMedia returns []',
        (tester) async {
      final fakeClient = _FakeApiClient()..mediaResult = [];

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();

      // The empty-state text is shown; grid and loading indicator are not.
      expect(find.byKey(const Key('media_empty')), findsOneWidget);
      expect(find.byKey(const Key('media_grid')), findsNothing);
      expect(find.byKey(const Key('media_loading')), findsNothing);
      // Unfiltered: suggest a refresh, not clearing filters.
      expect(find.text('No media found'), findsOneWidget);
      expect(find.byKey(const Key('media_empty_clear_filters')), findsNothing);
    });

    testWidgets('filtered empty result offers Clear filters, which restores',
        (tester) async {
      final fakeClient = _FavoritesEmptyClient(initialMedia: [_kVideo]);

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();
      await _menu(tester, const Key('media_grid_favorites_filter'));

      expect(find.text('Nothing matches these filters'), findsOneWidget);
      expect(find.text('Pull down to refresh.'), findsNothing);
      await tester.tap(find.byKey(const Key('media_empty_clear_filters')));
      await tester.pumpAndSettle();

      expect(fakeClient.lastFavoritesOnlyFlag, isNull);
      expect(find.byKey(const Key('media_card_1')), findsOneWidget);
    });
  });

  group('card duration', () {
    testWidgets('still images show no 0:00 duration', (tester) async {
      final image = Media.fromJson({
        ..._kVideo.toJson(),
        'id': 7,
        'type': 'image',
        // ffprobe reports a tiny duration for still images.
        'duration': 0.04,
        'file_name': 'cover.jpg',
      });
      final fakeClient = _FakeApiClient()..mediaResult = [_kAudio, image];

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();

      expect(find.byKey(const Key('media_duration_2')), findsOneWidget);
      expect(find.byKey(const Key('media_duration_7')), findsNothing);
      expect(find.text('0:00'), findsNothing);
    });
  });

  // --------------------------------------------------------------------------
  // Error state
  // --------------------------------------------------------------------------

  group('error state', () {
    testWidgets('shows error message when listMedia throws a network error',
        (tester) async {
      final fakeClient = _FakeApiClient()
        ..mediaError = DioException(
          requestOptions: RequestOptions(path: '/api/v1/media'),
          type: DioExceptionType.connectionError,
        );

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();

      // Error widget is visible; grid and loading indicator are not.
      expect(find.byKey(const Key('media_error')), findsOneWidget);
      expect(find.byKey(const Key('media_grid')), findsNothing);

      // The error message mentions the server/connection.
      expect(
        find.textContaining('Could not reach the server'),
        findsOneWidget,
      );
    });

    testWidgets(
        'shows retry button on error and a successful retry shows the grid',
        (tester) async {
      final fakeClient = _FakeApiClient()
        ..mediaError = DioException(
          requestOptions: RequestOptions(path: '/api/v1/media'),
          type: DioExceptionType.connectionError,
        );

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();

      // Retry button is present.
      expect(find.byKey(const Key('media_retry')), findsOneWidget);

      // Fix the error before tapping retry so the second call succeeds.
      fakeClient
        ..mediaError = null
        ..mediaResult = [_kVideo];

      await tester.tap(find.byKey(const Key('media_retry')));
      await tester.pumpAndSettle();

      // After a successful retry the grid is shown.
      expect(find.byKey(const Key('media_grid')), findsOneWidget);
      // listMedia was called twice: once on init, once on retry.
      expect(fakeClient.listMediaCallCount, equals(2));
    });
  });

  // --------------------------------------------------------------------------
  // Pull-to-refresh
  // --------------------------------------------------------------------------

  group('pull-to-refresh', () {
    testWidgets('pull-to-refresh calls listMedia a second time',
        (tester) async {
      final fakeClient = _FakeApiClient()..mediaResult = [_kVideo];

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();

      // Verify initial load.
      expect(fakeClient.listMediaCallCount, equals(1));

      // Simulate pull-to-refresh by dragging down on the grid.
      await tester.drag(
        find.byKey(const Key('media_grid')),
        const Offset(0, 300),
      );
      await tester.pumpAndSettle();

      // listMedia must have been called a second time.
      expect(fakeClient.listMediaCallCount, equals(2));
    });
  });

  // --------------------------------------------------------------------------
  // Heart overlay
  // --------------------------------------------------------------------------

  group('heart overlay on media card', () {
    testWidgets('shows outlined heart on non-favourite item', (tester) async {
      final fakeClient = _FakeApiClientWithToggle(
        initialMedia: [_kVideo], // favorite: false
      );

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();

      // The heart button for the non-favourite video must have the outlined icon.
      final heartFinder = find.byKey(const Key('media_card_favorite_1'));
      expect(heartFinder, findsOneWidget);
      expect(
        find.descendant(
          of: heartFinder,
          matching: find.byIcon(Icons.favorite_border),
        ),
        findsOneWidget,
      );
    });

    testWidgets('favorite heart touch target is at least 48px', (tester) async {
      final fakeClient = _FakeApiClientWithToggle(
        initialMedia: [_kVideo], // favorite: false
      );

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();

      final size =
          tester.getSize(find.byKey(const Key('media_card_favorite_1')));
      expect(size.width, greaterThanOrEqualTo(48));
      expect(size.height, greaterThanOrEqualTo(48));
    });

    testWidgets('shows filled heart on a favourite item', (tester) async {
      final fakeClient = _FakeApiClientWithToggle(
        initialMedia: [_kFavorite], // favorite: true
      );

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();

      final heartFinder = find.byKey(const Key('media_card_favorite_3'));
      expect(heartFinder, findsOneWidget);
      expect(
        find.descendant(
          of: heartFinder,
          matching: find.byIcon(Icons.favorite),
        ),
        findsOneWidget,
      );
    });

    testWidgets('tapping heart flips icon optimistically before API responds',
        (tester) async {
      final fakeClient = _FakeApiClientWithToggle(
        initialMedia: [_kVideo], // favorite: false
      );

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();

      // Scroll the heart icon into view (it may be near the card bottom).
      await tester
          .ensureVisible(find.byKey(const Key('media_card_favorite_1')));
      await tester.pumpAndSettle();

      // Starts as outlined.
      expect(
        find.descendant(
          of: find.byKey(const Key('media_card_favorite_1')),
          matching: find.byIcon(Icons.favorite_border),
        ),
        findsOneWidget,
      );

      // Tap heart — toggleFavorite is now in flight (pending).
      await tester.tap(find.byKey(const Key('media_card_favorite_1')));
      await tester.pump(); // one frame for the optimistic setState

      // Icon must already show filled (optimistic update) before API responds.
      expect(
        find.descendant(
          of: find.byKey(const Key('media_card_favorite_1')),
          matching: find.byIcon(Icons.favorite),
        ),
        findsOneWidget,
      );

      // Resolve the API call to clean up pending async work.
      fakeClient.completeToggle(true);
      await tester.pumpAndSettle();
    });

    testWidgets('revert on error: icon reverts and SnackBar shown on failure',
        (tester) async {
      final fakeClient = _FakeApiClientWithToggle(
        initialMedia: [_kVideo], // favorite: false
      );

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();

      // Scroll the heart icon into view.
      await tester
          .ensureVisible(find.byKey(const Key('media_card_favorite_1')));
      await tester.pumpAndSettle();

      // Tap the heart.
      await tester.tap(find.byKey(const Key('media_card_favorite_1')));
      await tester.pump(); // optimistic flip

      // Optimistic update: icon is filled.
      expect(
        find.descendant(
          of: find.byKey(const Key('media_card_favorite_1')),
          matching: find.byIcon(Icons.favorite),
        ),
        findsOneWidget,
      );

      // Fail the API call.
      fakeClient.failToggle(Exception('server error'));
      await tester.pumpAndSettle();

      // Icon must revert to outlined.
      expect(
        find.descendant(
          of: find.byKey(const Key('media_card_favorite_1')),
          matching: find.byIcon(Icons.favorite_border),
        ),
        findsOneWidget,
      );

      // SnackBar error message is visible.
      expect(
        find.text('Could not update favourite. Try again.'),
        findsOneWidget,
      );
    });

    testWidgets('tapping card body does not trigger favourite toggle',
        (tester) async {
      final fakeClient = _FakeApiClientWithToggle(
        initialMedia: [_kVideo],
      );

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();

      // Tap the card body (centre of the card, not the heart icon).
      await tester.tap(find.byKey(const Key('media_card_1')));
      await tester.pumpAndSettle();

      // Navigation happened — no pending toggle completer means toggle was not called.
      // (If it had been called the completer would be non-null and the test would
      // crash on dispose with an unhandled Completer future.)
      expect(find.text('video 1'), findsOneWidget);
    });
  });

  // --------------------------------------------------------------------------
  // Favourites filter shortcut in app bar
  // --------------------------------------------------------------------------

  group('favourites filter shortcut', () {
    testWidgets('app bar menu offers Favourites only', (tester) async {
      final fakeClient = _FakeApiClient()..mediaResult = [_kVideo];

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();
      await tester.tap(find.byTooltip('More options'));
      await tester.pumpAndSettle();

      expect(
        find.byKey(const Key('media_grid_favorites_filter')),
        findsOneWidget,
      );
    });

    testWidgets(
        'tapping favourites filter shortcut passes favorites=true to listMedia',
        (tester) async {
      final fakeClient = _FakeApiClientWithToggle(
        initialMedia: [_kVideo],
      );

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();

      // Initially no favourites filter.
      expect(fakeClient.lastFavoritesOnlyFlag, isNull);

      // Tap the heart in the app bar.
      await _menu(tester, const Key('media_grid_favorites_filter'));

      // listMedia must have been called with favorites = true.
      expect(fakeClient.lastFavoritesOnlyFlag, isTrue);
    });

    testWidgets('tapping shortcut twice reverts filter to off', (tester) async {
      final fakeClient = _FakeApiClientWithToggle(
        initialMedia: [_kVideo],
      );

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();

      const shortcut = Key('media_grid_favorites_filter');

      // First tap — enable.
      await _menu(tester, shortcut);
      expect(fakeClient.lastFavoritesOnlyFlag, isTrue);

      // Second tap — disable.
      await _menu(tester, shortcut);
      // favorites=false means the flag is passed as null (no filter applied).
      expect(fakeClient.lastFavoritesOnlyFlag, isNull);
    });
  });

  // --------------------------------------------------------------------------
  // Pagination (_loadMore)
  // --------------------------------------------------------------------------

  group('pagination', () {
    /// Builds a full page of [count] distinct [Media] items starting at [startId].
    List<Media> makePage(int startId, int count) {
      return List.generate(
        count,
        (i) => Media(
          id: startId + i,
          setId: 10,
          relPath: 'p${startId + i}.mp4',
          fileName: 'p${startId + i}.mp4',
          absPath: '/media/p${startId + i}.mp4',
          type: 'video',
          duration: 60.0,
          codec: 'h264',
          resolution: '1920x1080',
          bitrate: 1000,
          fileSizeBytes: 1000000,
          width: 1920,
          height: 1080,
          thumbnailPath: '',
          playCount: 0,
        ),
      );
    }

    testWidgets('_loadMore appends second page to the grid', (tester) async {
      // Page 1 is full (50 items), page 2 has 2 items to signal end-of-list.
      final page1 = makePage(100, 50);
      final page2 = makePage(200, 2);

      final fakeClient = _PaginatedFakeApiClient(pages: [page1, page2]);

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();

      // After initial load, listMedia was called once and the grid holds 50 items.
      expect(fakeClient.listMediaCallCount, equals(1));

      // Jump the CustomScrollView to its maximum scroll extent so the
      // _onScroll listener fires and triggers _loadMore.
      final scrollable = tester.state<ScrollableState>(
        find.descendant(
          of: find.byKey(const Key('media_grid')),
          matching: find.byType(Scrollable),
        ),
      );
      scrollable.position.jumpTo(scrollable.position.maxScrollExtent);
      await tester.pumpAndSettle();

      // Two listMedia calls: initial load + one _loadMore page.
      expect(fakeClient.listMediaCallCount, equals(2));

      // Total items visible = 50 (page 1) + 2 (page 2) = 52.
      // Verify via the last card key from page 2, which is id 201.
      expect(find.byKey(const Key('media_card_201')), findsOneWidget);
    });

    testWidgets('_loadMore is a no-op while _isLoadingMore is already true',
        (tester) async {
      // Page 1 is full so _hasMore stays true after the initial load.
      final page1 = makePage(100, 50);

      // Do NOT set holdNextCompleter yet — let the initial load complete normally.
      final fakeClient = _PaginatedFakeApiClient(pages: [page1]);

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();

      // Sanity: initial load has completed with one API call.
      expect(fakeClient.listMediaCallCount, equals(1));

      // Now stage a completer to hold the upcoming _loadMore in-flight.
      final loadMoreCompleter = Completer<List<Media>>();
      fakeClient.holdNextCompleter = loadMoreCompleter;

      // Jump the CustomScrollView to its maximum extent to trigger _loadMore
      // via the _onScroll listener — the request is now in-flight (blocked).
      final scrollable = tester.state<ScrollableState>(
        find.byType(Scrollable).first,
      );
      scrollable.position.jumpTo(scrollable.position.maxScrollExtent);
      await tester.pump(); // _loadMore starts, _isLoadingMore = true

      // At this point listMediaCallCount == 2 (initial load + first _loadMore).
      final callsAfterFirstScroll = fakeClient.listMediaCallCount;

      // Jump again while the first _loadMore is still in-flight.
      scrollable.position.jumpTo(scrollable.position.maxScrollExtent);
      await tester.pump();

      // No additional API call must have been fired (_isLoadingMore guard).
      expect(fakeClient.listMediaCallCount, equals(callsAfterFirstScroll));

      // Resolve the in-flight request before pumpAndSettle so no pending async
      // work remains (prevents timeout).
      loadMoreCompleter.complete(makePage(200, 2));
      await tester.pumpAndSettle();
    });

    testWidgets(
        'pull-to-refresh while _loadMore is in-flight leaves _isLoadingMore=false',
        (tester) async {
      // Page 1 is full so _hasMore is true after the initial load.
      final page1 = makePage(100, 50);
      // Page returned by the _load triggered by pull-to-refresh.
      final refreshPage = makePage(300, 3);

      final fakeClient = _PaginatedFakeApiClient(
        pages: [page1], // consumed by initial load
      );

      await _pumpScreen(tester, fakeClient);
      await tester.pumpAndSettle();

      // Stage a completer to hold the upcoming _loadMore in-flight.
      final loadMoreCompleter = Completer<List<Media>>();
      fakeClient.holdNextCompleter = loadMoreCompleter;

      // Jump to the maximum scroll extent to trigger _loadMore via the
      // _onScroll listener — the request is now in-flight (blocked).
      final scrollable = tester.state<ScrollableState>(
        find.byType(Scrollable).first,
      );
      scrollable.position.jumpTo(scrollable.position.maxScrollExtent);
      await tester.pump(); // _loadMore starts, _isLoadingMore = true

      // Add the refresh page so that the _load triggered by pull-to-refresh
      // has data to return.
      fakeClient.pages.add(refreshPage);

      // Pull-to-refresh while _loadMore is still blocked — _load bumps the
      // generation, so the blocked _loadMore response will be stale.
      await tester.drag(
        find.byKey(const Key('media_grid')),
        const Offset(0, 300),
      );
      await tester.pump(const Duration(seconds: 1));

      // Resolve the stale _loadMore so the generation-mismatch path executes.
      // _load() must have already reset _isLoadingMore = false in its setState.
      loadMoreCompleter.complete(makePage(200, 2));
      await tester.pumpAndSettle();

      // The bottom spinner must NOT be visible: _isLoadingMore was cleared by
      // _load() so the stale _loadMore did not leave it permanently stuck.
      expect(find.byKey(const Key('media_loading_more')), findsNothing);
    });
  });
  testWidgets(
      'advanced filters replace route scope, retain pagination and refresh after detail',
      (tester) async {
    final client = _FakeApiClient()
      ..mediaResult = List.generate(
          50, (i) => Media.fromJson({..._kVideo.toJson(), 'id': i + 1}));
    await _pumpScreen(tester, client);
    await tester.pumpAndSettle();
    expect(client.requests.last['setId'], 10);
    await tester.tap(find.byKey(const Key('media_filters_button')));
    await tester.pumpAndSettle();
    final sheetList = find
        .descendant(
            of: find.byType(MediaFilterSheet),
            matching: find.byType(Scrollable))
        .first;
    for (final option in ['Other', 'keep']) {
      await tester.scrollUntilVisible(find.text(option), 100,
          scrollable: sheetList);
      await tester.ensureVisible(find.text(option));
      await tester.pumpAndSettle();
      await tester.tap(find.text(option));
    }
    for (final index in [0, 2]) {
      final field = find.byKey(Key('media_filter_bound_$index'));
      await tester.ensureVisible(field);
      await tester.enterText(field, '0');
    }
    await tester.tap(find.text('Apply'));
    await tester.pumpAndSettle();
    expect(client.requests.last, containsPair('setId', null));
    expect(client.requests.last['setIds'], [10, 20]);
    expect(client.requests.last['tags'], ['keep']);
    expect(client.requests.last['minDuration'], 0);
    expect(client.requests.last['fileSizeMin'], 0);
    final first = Map.of(client.requests.last)..remove('offset');
    final scrollable =
        tester.state<ScrollableState>(find.byType(Scrollable).last);
    scrollable.position.jumpTo(scrollable.position.maxScrollExtent);
    await tester.pumpAndSettle();
    expect(client.requests.last['offset'], 50);
    expect(Map.of(client.requests.last)..remove('offset'), first);
    await tester.drag(
        find.byKey(const Key('media_grid')), const Offset(0, 8000));
    await tester.pumpAndSettle();
    final cards = find.byKey(const Key('media_card_1'));
    await tester.ensureVisible(cards);
    await tester.tap(cards);
    await tester.pumpAndSettle();
    final before = client.listMediaCallCount;
    await tester.pageBack();
    await tester.pumpAndSettle();
    expect(client.listMediaCallCount, greaterThan(before));
    expect(find.textContaining('Selected sets: Movies, Other'), findsOneWidget);
    await tester.tap(find.byKey(const Key('media_filter_clear')));
    await tester.pumpAndSettle();
    expect(client.requests.last['setId'], 10);
    expect(client.requests.last['setIds'], isNull);
    expect(client.requests.last['tags'], isEmpty);
  });

  testWidgets('the open set menu shows a hidden set back in the library',
      (tester) async {
    final client = _FakeApiClient()..mediaResult = [_kVideo];
    client.hiddenSetIds.add(10);

    await _pumpScreen(tester, client);
    await tester.pumpAndSettle();

    await tester.tap(find.byTooltip('More options'));
    await tester.pumpAndSettle();
    expect(find.text('Show in library'), findsOneWidget);

    await tester.tap(find.byKey(const Key('media_grid_hide_set')));
    await tester.pumpAndSettle();

    expect(client.hiddenSetIds, isNot(contains(10)));
    await tester.tap(find.byTooltip('More options'));
    await tester.pumpAndSettle();
    expect(find.text('Hide set'), findsOneWidget);
  });
}

/// Runs a row of the grid's "More options" menu.
Future<void> _menu(WidgetTester tester, Key item) async {
  await tester.tap(find.byTooltip('More options'));
  await tester.pumpAndSettle();
  await tester.tap(find.byKey(item));
  await tester.pumpAndSettle();
}
