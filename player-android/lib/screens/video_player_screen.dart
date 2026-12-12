import '../providers/server_endpoint_provider.dart';
import 'dart:async';
import 'dart:math';
import 'dart:io';

import 'package:chewie/chewie.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'media_playback_navigation.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:video_player/video_player.dart';
import 'package:video_player_platform_interface/video_player_platform_interface.dart'
    as platform;

import '../api/player_api_client.dart';
import '../models/media.dart';
import '../services/music_sequence.dart';
import '../api/dio_client.dart';
import '../providers/api_client_provider.dart';
import '../providers/cast_provider.dart';
import '../providers/playback_session_provider.dart';
import '../providers/progress_queue_provider.dart';
import '../providers/playback_cache_provider.dart';
import '../services/playback_cache.dart';
import '../services/playback_cache_access.dart';
import '../services/playback_request.dart';
import '../services/playback_source_resolver.dart';
import '../services/shared_video_events.dart';
import '../services/playback_session_coordinator.dart';
import '../utils/playback_errors.dart';
import '../widgets/cast_controls.dart';
import '../widgets/playback_loading_view.dart';
import '../widgets/personal_media_actions.dart';
import '../widgets/overflow_menu.dart';
import '../widgets/video_crop.dart';
import '../services/personal_media_store.dart';
import 'cast_screen_mixin.dart';
import 'playback_preparation_mixin.dart';

// How often progress updates are emitted to the server while playing.
const _kProgressInterval = Duration(seconds: 5);

// Playback fraction at which the item is considered finished (95 %).
const _kFinishedThreshold = 0.95;

// ---------------------------------------------------------------------------
// VideoPlayerScreen
// ---------------------------------------------------------------------------

/// Full-screen video player that streams original bytes from `/download`,
/// or from `/compat` when the server marks the item as transcoded.
///
/// Design decisions:
///   - A compatibility stream is probed first ([PlaybackPreparationMixin]):
///     while the server is still transcoding it answers 503, which the native
///     player could only report as a broken source.
///   - Failures are shown as a readable sentence ([playbackErrorMessage]),
///     never as the raw exception text.
///   - [ConsumerStatefulWidget] gives access to Riverpod providers while
///     holding the mutable controller state in [State].
///   - Bearer token is attached via `httpHeaders` on [VideoPlayerController]
///     so the native platform layer (ExoPlayer / AVPlayer) can authenticate
///     directly without routing bytes through Dart.
///   - Progress updates and the finished command are stored by the queue,
///     which retries network failures without interrupting playback.
///   - Both controllers are disposed in [dispose] to prevent resource leaks.
///   - All async continuations guard on [mounted] before calling [setState].
class VideoPlayerScreen extends ConsumerStatefulWidget {
  const VideoPlayerScreen({
    super.key,
    required this.mediaId,
    this.mediaUrl,
    this.mediaTitle,
    this.startPosition,
    this.isPublicShare = false,
    this.request,
    this.serverUserId = 0,
    this.sequence = const [],
    this.traverseFolders = false,
    this.shuffleRandom,
  });

  /// The media item identifier extracted from the '/video/:mediaId' route path.
  final String mediaId;

  /// The resolved HLS/direct stream URL, optionally provided as route extra.
  /// When null, the screen starts from [PlayerApiClient.streamUrl] and looks
  /// the item up to learn whether the server wants its compatibility stream
  /// played instead, so the URL rules stay in the API client.
  final String? mediaUrl;

  /// Readable file name or episode title for the app bar. Falls back to a generic label when the
  /// caller has no loaded metadata.
  final String? mediaTitle;

  /// Optional start position in seconds, forwarded from the continue-watching
  /// screen to resume at the saved position without an extra API round-trip.
  /// When null, [PlayerApiClient.getMediaProgress] is called instead.
  final double? startPosition;
  final bool isPublicShare;
  final PlaybackRequest? request;
  final int serverUserId;
  final List<Media> sequence;
  final bool traverseFolders;

  /// Optional random source for reproducible sequence tests.
  final Random? shuffleRandom;

  @override
  ConsumerState<VideoPlayerScreen> createState() => _VideoPlayerScreenState();
}

// ---------------------------------------------------------------------------
// State
// ---------------------------------------------------------------------------

class _VideoPlayerScreenState extends ConsumerState<VideoPlayerScreen>
    with WidgetsBindingObserver, PlaybackPreparationMixin, CastScreenMixin {
  // Nullable until initialisation completes (or fails).
  VideoPlayerController? _videoController;
  ChewieController? _chewieController;

  // Shown in the error view (with Retry) when non-null: why starting or
  // continuing playback failed, or that another item took over the player.
  String? _error;

  // While a failed session is being stopped: the reason to show instead of
  // the generic "stopped" text, so the latter never flashes before it.
  String? _failureMessage;

  // Where this item last was while it played on this screen; Retry resumes
  // here. Null before playback progressed and once "finished" was recorded.
  Duration? _lastKnownPosition;

  // Set when casting ended: load the item where the TV left it, but do not
  // start playing on the phone by surprise.
  bool _startPaused = false;

  // Position at which the native player reported the end. While set, the
  // position is not remembered: the player rests at the end until a replay.
  Duration? _completedAt;

  // Chewie's fullscreen route while it is open (see [_leaveFullScreen]).
  ModalRoute<Object?>? _fullScreenRoute;

  // True while Retry stops the previous session: that stop is part of
  // starting over, so it must not replace the spinner with "stopped".
  bool _restarting = false;

  // True while the controllers are being set up; shows a full-screen spinner.
  bool _isLoading = true;

  // Prevents emitting a "finished" update more than once per playback session.
  bool _finishedEmitted = false;
  bool _finishedPending = false;
  int _initGeneration = 0;
  PlaybackRequest? _activeRequest;
  PlaybackSessionLease? _sessionLease;
  StreamSubscription<platform.VideoEvent>? _completionSubscription;
  bool _nativeCompleted = false;
  Media? _sequenceMedia;
  List<Media>? _videoSequence;
  bool _shuffle = false;
  bool _advancing = false;
  bool _resumeFullscreen = false;

  // Crop to screen in fullscreen (see video_crop.dart). It outlives each
  // Chewie controller, so a cropped playlist stays cropped when the next
  // video reopens fullscreen; leaving fullscreen turns it off, as on the web
  // (see the listener in [_createChewieController]).
  // Not disposed in [dispose]: Chewie's fullscreen route may still be
  // unmounting its listeners then, and an idle notifier holds no resources.
  final ValueNotifier<bool> _cropToScreen = ValueNotifier<bool>(false);
  bool _expandedSequence = false;
  List<Media>? _canonicalVideos;

  Future<void> _expandVideos() async {
    if (_expandedSequence || !widget.traverseFolders || _videos.isEmpty) return;
    final generation = _initGeneration;
    final media =
        await browseMusicSet(ref.read(apiClientProvider), _videos.first.setId);
    if (!mounted || generation != _initGeneration) return;
    _videoSequence = media.where((media) => media.type == 'video').toList();
    _canonicalVideos = List.of(_videos);
    _expandedSequence = true;
  }

  List<Media> get _videos => _videoSequence ??=
      widget.sequence.where((media) => media.type == 'video').toList();

  Future<void> _toggleShuffle() async {
    final generation = _initGeneration;
    try {
      await _expandVideos();
    } catch (_) {
      if (mounted) {
        ScaffoldMessenger.of(context).showSnackBar(const SnackBar(
            content: Text(
                'Could not load videos. Check your connection and retry.')));
      }
      return;
    }
    if (!mounted || generation != _initGeneration) return;
    setState(() {
      _shuffle = !_shuffle;
      final current = _sequenceMedia?.id ?? int.tryParse(widget.mediaId);
      final index = _videos.indexWhere((media) => media.id == current);
      if (index < 0) return;
      final prefix = _videos.take(index + 1).toList();
      final remaining = _videos.skip(index + 1).toList();
      if (_shuffle) {
        remaining.shuffle(widget.shuffleRandom);
      } else {
        final order = {
          for (var i = 0; i < (_canonicalVideos ?? widget.sequence).length; i++)
            (_canonicalVideos ?? widget.sequence)[i].id: i
        };
        remaining.sort((a, b) => order[a.id]!.compareTo(order[b.id]!));
      }
      _videoSequence = [...prefix, ...remaining];
    });
  }

  Future<void> _advanceVideo(_PlaybackAttempt attempt) async {
    if (_advancing || !_isCurrent(attempt) || isCastingRequest) return;
    if (_videos.length < 2 && !widget.traverseFolders) return;
    _advancing = true;
    try {
      final currentID = _sequenceMedia?.id ?? int.tryParse(widget.mediaId);
      var index = _videos.indexWhere((media) => media.id == currentID);
      if (!_shuffle && index + 1 >= _videos.length) {
        try {
          await _expandVideos();
        } catch (_) {
          // The loaded sequence stays playable when optional folder discovery fails.
        }
        if (!_isCurrent(attempt)) return;
        index = _videos.indexWhere((media) => media.id == currentID);
      }
      if (_shuffle && index == _videos.length - 1 && _videos.length > 1) {
        final current = _videos[index];
        final remaining = _videos.take(index).toList()
          ..shuffle(widget.shuffleRandom);
        _videoSequence = [...remaining, current];
      }
      if (index < 0 || _videos.length < 2) return;
      await _recordProgress(attempt.request, lease: attempt.lease, force: true);
      if (!_isCurrent(attempt)) return;
      _resumeFullscreen = _chewieController?.isFullScreen == true;
      _sequenceMedia = _videos[(index + 1) % _videos.length];
      _lastKnownPosition = null;
      await _retry();
    } catch (_) {
      if (mounted) {
        ScaffoldMessenger.of(context).showSnackBar(const SnackBar(
            content: Text(
                'Could not load the next video. Check your connection and retry.')));
      }
    } finally {
      _advancing = false;
    }
  }

  int? _nativePlayerId;
  Future<void> _progressWrite = Future<void>.value();

  // Periodic timer that fires every [_kProgressInterval] while playing.
  Timer? _progressTimer;

  // ---------------------------------------------------------------------------
  // Lifecycle
  // ---------------------------------------------------------------------------

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    // Defer initialisation so all Riverpod provider overrides are applied
    // before we read from [ref] (important for widget tests).
    WidgetsBinding.instance.addPostFrameCallback((_) => _initPlayer());
  }

  @override
  void didUpdateWidget(covariant VideoPlayerScreen oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.request?.identity != widget.request?.identity ||
        oldWidget.request?.sourceUri != widget.request?.sourceUri ||
        oldWidget.request?.title != widget.request?.title ||
        oldWidget.request?.startPosition != widget.request?.startPosition ||
        oldWidget.mediaId != widget.mediaId ||
        oldWidget.serverUserId != widget.serverUserId ||
        oldWidget.startPosition != widget.startPosition ||
        oldWidget.mediaUrl != widget.mediaUrl ||
        oldWidget.isPublicShare != widget.isPublicShare) {
      _sequenceMedia = null;
      _videoSequence = null;
      _expandedSequence = false;
      _canonicalVideos = null;
      _shuffle = false;
      _initGeneration++;
      // A changed widget may be a different item: its position is unknown.
      _lastKnownPosition = null;
      setState(() {
        cancelPlaybackPreparation();
        _isLoading = true;
        _error = null;
      });
      WidgetsBinding.instance.addPostFrameCallback((_) => _initPlayer());
    }
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    // Do not replace durable resume with the initial position during setup.
    if (_isLoading || state == AppLifecycleState.resumed) return;
    final request = _activeRequest;
    final lease = _sessionLease;
    if (request != null && lease?.isCurrent == true) {
      unawaited(_recordProgress(request, lease: lease, force: true));
    }
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    _disposing = true;
    _progressTimer?.cancel();
    final lease = _sessionLease;
    if (lease != null && lease.isCurrent) {
      unawaited(lease.stop());
    } else {
      unawaited(_stopOwnedSession());
    }
    super.dispose();
  }

  // ---------------------------------------------------------------------------
  // Player initialisation
  // ---------------------------------------------------------------------------

  /// Initializes the typed source with a content-URI or network controller,
  /// applies its resume position, and starts controls and progress reporting.
  /// Ownership is checked after each async step before the controller can
  /// start playback. A server compatibility stream is awaited before the
  /// native player is created.
  Future<void> _initPlayer() async {
    if (!mounted) return;
    final generation = _initGeneration;
    final request = await _resolveRequest();
    if (!mounted || generation != _initGeneration) return;
    if (ref.read(castControllerProvider).isCasting(request.identity)) {
      // Reopened while it plays on a cast device: show the remote controls.
      setState(() {
        _activeRequest = request;
        _isLoading = false;
        _error = null;
      });
      return;
    }
    final lease = await _claimSession(request, generation);
    if (lease == null) return;
    final attempt = _PlaybackAttempt(request, lease, generation);
    _sessionLease = lease;
    _activeRequest = request;
    setState(() {
      _isLoading = true;
      _error = null;
    });
    final headers = await _readHeaders(attempt);
    if (headers == null || !_isCurrent(attempt)) return;
    if (!await _streamIsPlayable(attempt)) return;
    await _startPlayback(attempt, headers);
  }

  /// True while [attempt] is the one this screen is showing and still owns
  /// the shared player.
  bool _isCurrent(_PlaybackAttempt attempt) =>
      mounted &&
      attempt.generation == _initGeneration &&
      attempt.lease.isCurrent;

  /// Takes over the player from whatever was playing. Returns null when the
  /// claim failed (error shown) or this attempt was superseded meanwhile.
  Future<PlaybackSessionLease?> _claimSession(
    PlaybackRequest request,
    int generation,
  ) async {
    final PlaybackSessionLease? lease;
    try {
      lease = await ref.read(playbackSessionCoordinatorProvider).claim(
            kind: request.kind,
            identity: request.identity,
            stop: _stopOwnedSession,
            sourceUri: request.sourceUri.toString(),
          );
    } catch (error) {
      _showError(error, request, generation);
      return null;
    }
    if (lease == null) return null;
    if (!mounted || generation != _initGeneration) {
      await lease.release();
      return null;
    }
    return lease;
  }

  /// Reads the request headers for the native player. Only server requests
  /// read account credentials. Returns null when that failed (error shown).
  Future<Map<String, String>?> _readHeaders(_PlaybackAttempt attempt) async {
    final request = attempt.request;
    if (request is! ServerPlaybackRequest) return <String, String>{};
    try {
      return await accountRequestHeaders(
        uri: request.sourceUri,
        baseUrl: Uri.parse(request.serverOrigin),
        storage: ref.read(tokenStorageProvider),
        cookieJar: ref.read(cookieJarProvider),
        mutations: ref.read(credentialMutationQueueProvider),
      );
    } catch (error) {
      if (_isCurrent(attempt)) {
        await attempt.lease.release();
        _showError(error, request, attempt.generation);
      }
      return null;
    }
  }

  /// Waits for a server compatibility stream to be ready. Returns false when
  /// playback must not start: this attempt was superseded, preparing failed
  /// (error shown), or another item took the player meanwhile (the "stopped"
  /// state with Retry is shown instead of a spinner that would never end).
  Future<bool> _streamIsPlayable(_PlaybackAttempt attempt) async {
    try {
      final ready = await waitUntilPlayable(
        attempt.request,
        current: () => _isCurrent(attempt),
      );
      if (ready && _isCurrent(attempt)) return true;
      _showMessage(kPlaybackStoppedMessage, attempt.generation);
      return false;
    } catch (error) {
      if (!_isCurrent(attempt)) return false;
      await attempt.lease.release();
      _showError(error, attempt.request, attempt.generation);
      return false;
    }
  }

  /// Creates and initializes the native player, restores the saved position,
  /// shows the controls and starts playing. Any failure tears the player
  /// down again and ends in the error view.
  Future<void> _startPlayback(
    _PlaybackAttempt attempt,
    Map<String, String> headers,
  ) async {
    final request = attempt.request;
    VideoPlayerController? controller;
    try {
      final sourceUri = request is ServerPlaybackRequest
          ? await ref
              .read(serverEndpointRouterProvider)
              .mediaUri(request.sourceUri)
          : request.sourceUri;
      if (!_isCurrent(attempt)) return;
      final cached = await _cachedVideo(request, sourceUri, headers);
      if (!_isCurrent(attempt)) return;
      controller = cached != null
          ? VideoPlayerController.file(File.fromUri(cached))
          : request is OfflinePlaybackRequest
              ? VideoPlayerController.file(File.fromUri(request.sourceUri))
              : request is LocalPlaybackRequest
                  ? VideoPlayerController.contentUri(request.sourceUri)
                  : VideoPlayerController.networkUrl(
                      sourceUri,
                      httpHeaders: headers,
                    );
      // Track the controller while initialization is pending so a library
      // mutation or ownership transfer can dispose its URI before releasing it.
      _videoController = controller;
      SharedVideoEvents.install();
      await controller.initialize();
      if (!await _stillOwns(attempt, controller)) return;

      // ignore: invalid_use_of_visible_for_testing_member
      final nativePlayerId = controller.playerId;
      _nativePlayerId = nativePlayerId;
      final resumePosition = await _readResumePosition(request);
      if (!await _stillOwns(attempt, controller)) return;
      await _applyResumePosition(controller, nativePlayerId, resumePosition);
      if (!await _stillOwns(attempt, controller)) return;

      _watchCompletion(attempt, nativePlayerId);
      _showPlayer(attempt, controller, nativePlayerId);
      if (cached == null) _cacheVideo(request, sourceUri, headers);
      await _playController(controller, attempt.lease, nativePlayerId);
    } catch (error) {
      final message = _failureText(error, request);
      await _cleanUpFailedStart(attempt, controller, message);
      _showMessage(message, attempt.generation);
    }
  }

  bool _cacheable(PlaybackRequest request) =>
      request is ServerPlaybackRequest &&
      request.userId > 0 &&
      !isCompatStreamUrl(request.sourceUri);

  String _videoCacheKey(PlaybackCache cache, ServerPlaybackRequest request) =>
      cache.key(request.serverOrigin, request.userId, request.mediaId, 'video');

  /// Returns a still-authorized cached copy of [request], if any. A changed
  /// ETag or denied access discards it; without a network the copy is used.
  Future<Uri?> _cachedVideo(PlaybackRequest request, Uri transport,
      Map<String, String> headers) async {
    if (!_cacheable(request)) return null;
    final cache = ref.read(playbackCacheProvider);
    try {
      await cache.initialize();
      final key = _videoCacheKey(cache, request as ServerPlaybackRequest);
      final saved = await cache.lookup(key, protect: false);
      if (saved == null) return null;
      try {
        if (await validateCachedAudio(transport, headers, cache.etag(key))) {
          return saved;
        }
      } catch (error) {
        if (cacheTransportFailure(error)) return saved;
        if (cacheAccessDenied(error)) await cache.invalidate(key);
        return null;
      }
      await cache.remove(key);
    } catch (_) {}
    return null;
  }

  /// Copies a streamed server video into the playback cache in the
  /// background while the account that started it stays signed in.
  void _cacheVideo(
      PlaybackRequest request, Uri transport, Map<String, String> headers) {
    if (!_cacheable(request)) return;
    final server = request as ServerPlaybackRequest;
    final cache = ref.read(playbackCacheProvider);
    final mutations = ref.read(credentialMutationQueueProvider);
    final generation = mutations.generation;
    unawaited(cache
        .download(
          key: _videoCacheKey(cache, server),
          uri: transport,
          headers: headers,
          title: server.title,
          mediaId: server.mediaId,
          sourceName: server.sourceName,
          kind: 'video',
          origin: server.serverOrigin,
          userId: server.userId,
          authorized: () =>
              generation == mutations.generation &&
              mutations.credentialsEnabled &&
              mutations.credentialOrigin == server.serverOrigin,
        )
        .catchError((_) {}));
  }

  /// Disposes [controller] and returns false when [attempt] was superseded
  /// while an async setup step was pending.
  Future<bool> _stillOwns(
    _PlaybackAttempt attempt,
    VideoPlayerController controller,
  ) async {
    if (_isCurrent(attempt)) return true;
    await _disposeController(controller);
    return false;
  }

  /// The position to resume at. After a Retry that is where this screen
  /// last saw the item play: the caller's start position and the saved one
  /// are both older by then, and starting from them would also write that
  /// older position over the newer progress. Otherwise it is the position
  /// the caller passed, else the saved one; that lookup is optional and a
  /// provider error starts at zero.
  Future<double?> _readResumePosition(PlaybackRequest request) async {
    final lastKnown = _lastKnownPosition;
    if (lastKnown != null) return lastKnown.inMilliseconds / 1000.0;
    final readPosition = request.readPosition;
    if (request.startPosition != null || readPosition == null) {
      return request.startPosition;
    }
    try {
      return await readPosition();
    } catch (_) {
      return null;
    }
  }

  Future<void> _applyResumePosition(
    VideoPlayerController controller,
    int nativePlayerId,
    double? resumePosition,
  ) async {
    if (resumePosition == null || resumePosition <= 0) return;
    try {
      final position = Duration(milliseconds: (resumePosition * 1000).round());
      if (controller.value.duration <= Duration.zero) {
        // The plugin clamps seeks to its (unknown, zero) duration, so seek
        // the native player directly and mirror the position.
        await platform.VideoPlayerPlatform.instance
            .seekTo(nativePlayerId, position);
        controller.value =
            controller.value.copyWith(position: position, isCompleted: false);
      } else {
        await controller.seekTo(position);
      }
    } catch (_) {
      // A stale saved position must not prevent playback.
    }
  }

  /// Observes the shared native event stream for completion rather than
  /// isCompleted, which also becomes true on zero-duration polls.
  void _watchCompletion(_PlaybackAttempt attempt, int nativePlayerId) {
    final events =
        platform.VideoPlayerPlatform.instance.videoEventsFor(nativePlayerId);
    _nativeCompleted = false;
    _completedAt = null;
    if (!events.isBroadcast) return;
    _completionSubscription = events.listen((event) {
      if (event.eventType == platform.VideoEventType.completed &&
          _isCurrent(attempt)) {
        _nativeCompleted = true;
        _lastKnownPosition = null;
        // Unknown without a controller; null then, so remembering cannot
        // get stuck waiting for a position below zero.
        final controller = _videoController;
        _completedAt =
            controller == null ? null : _playbackPosition(controller);
        unawaited(_advanceVideo(attempt));
        unawaited(_recordProgress(
          attempt.request,
          lease: attempt.lease,
          force: true,
        ));
      }
    }, onError: (Object _) {
      // The controller's existing subscription handles native errors.
    });
  }

  /// Swaps the spinner for the Chewie player and starts progress reporting
  /// and the watch for failures after this point.
  void _showPlayer(
    _PlaybackAttempt attempt,
    VideoPlayerController controller,
    int nativePlayerId,
  ) {
    final chewieController =
        _createChewieController(attempt, controller, nativePlayerId);
    setState(() {
      _videoController = controller;
      _chewieController = chewieController;
      _isLoading = false;
      _error = null;
    });
    final request = attempt.request;
    if (request.savePosition != null && request.markFinished != null) {
      _startProgressTicker(request, attempt.lease);
    }
    _watchPlayback(attempt, controller);
    if (_resumeFullscreen) {
      _resumeFullscreen = false;
      WidgetsBinding.instance.addPostFrameCallback((_) {
        if (_isCurrent(attempt) &&
            identical(_chewieController, chewieController)) {
          chewieController.enterFullScreen();
        }
      });
    }
  }

  ChewieController _createChewieController(
    _PlaybackAttempt attempt,
    VideoPlayerController controller,
    int nativePlayerId,
  ) {
    // Safety net: [_watchPlayback] replaces the whole player with the error
    // view, but should a failed player still be drawn (a missed event), it
    // shows words, not a bare icon. Chewie uses [errorBuilder] in its own
    // controls; the unknown-duration controls replace those and get the
    // same notice.
    Widget errorNotice() => _buildPlayerErrorNotice(attempt.request);
    final chewie = ChewieController(
      videoPlayerController: controller,
      autoPlay: false,
      looping: false,
      allowFullScreen: true,
      allowMuting: true,
      showOptions: false,
      // Fullscreen starts clean; controls auto-hide quickly so the picture stays primary.
      showControlsOnInitialize: false,
      hideControlsTimer: const Duration(seconds: 2),
      errorBuilder: (context, _) => errorNotice(),
      routePageBuilder: _buildFullScreenPage,
      // Drawn between Chewie's video and its controls; shows the cropped
      // picture only while fullscreen crop is on.
      overlay: VideoCropOverlay(controller: controller, crop: _cropToScreen),
      customControls: controller.value.duration <= Duration.zero
          ? _UnknownDurationControls(
              controller: controller,
              errorNotice: errorNotice,
              onPlay: () =>
                  _playController(controller, attempt.lease, nativePlayerId),
            )
          : null,
    );
    // Leaving fullscreen ends the crop, so the next fullscreen starts with
    // the whole picture. A track change does close this controller's
    // fullscreen route too ([_leaveFullScreen] during the restart, after
    // which Chewie calls exitFullScreen on it), but the next video reopens
    // fullscreen ([_resumeFullscreen]), so that exit keeps the crop, as on
    // the web. The listener is never removed: it only touches the
    // long-lived notifier.
    chewie.addListener(() {
      if (_resumeFullscreen || _restarting) return;
      if (!chewie.isFullScreen && _cropToScreen.value) {
        _cropToScreen.value = false;
      }
    });
    return chewie;
  }

  /// The page of Chewie's fullscreen route: its default layout plus the
  /// crop-to-screen toggle. Built here also to learn which route it is:
  /// Chewie does not expose that route, and closing fullscreen through
  /// Chewie pops whatever route is on top.
  Widget _buildFullScreenPage(
    BuildContext context,
    Animation<double> animation,
    Animation<double> secondaryAnimation,
    ChewieControllerProvider controllerProvider,
  ) {
    _fullScreenRoute = ModalRoute.of(context);
    return Scaffold(
      resizeToAvoidBottomInset: false,
      body: VideoCropFullscreenFrame(
        crop: _cropToScreen,
        child: GestureDetector(
          key: const Key('video_player_fullscreen_double_tap'),
          behavior: HitTestBehavior.opaque,
          onDoubleTap: () => controllerProvider.controller.toggleFullScreen(),
          child: Container(
            alignment: Alignment.center,
            color: Colors.black,
            child: controllerProvider,
          ),
        ),
      ),
    );
  }

  /// Follows the playing controller: remembers where playback is, for
  /// Retry, and replaces the player with the error view (and its Retry
  /// button) when the native player fails after it started — a connection
  /// lost for good, a rendition that vanished, or a codec it cannot decode
  /// further in.
  void _watchPlayback(
    _PlaybackAttempt attempt,
    VideoPlayerController controller,
  ) {
    void listener() {
      if (controller.value.hasError) {
        controller.removeListener(listener);
        if (_isCurrent(attempt)) unawaited(_failPlayback(attempt));
      } else if (_isCurrent(attempt)) {
        _rememberPosition(controller, attempt.request);
      }
    }

    controller.addListener(listener);
  }

  /// Keeps [_lastKnownPosition] current. The plugin's error state carries no
  /// position, so it has to be noted while playback still works.
  ///
  /// Zero counts once playback has progressed (the user sought back to the
  /// start); before that it only means "not started". Past the finished
  /// threshold the position is kept until "finished" was actually recorded:
  /// forgetting it earlier would let a failure in between restart from the
  /// stale route position. After that it is forgotten, so replaying starts
  /// by the usual rules rather than at the end.
  void _rememberPosition(
    VideoPlayerController controller,
    PlaybackRequest request,
  ) {
    final value = controller.value;
    if (!value.isInitialized) return;
    final position = _playbackPosition(controller);
    final completedAt = _completedAt;
    if (completedAt != null) {
      // Resting at the end. A replay shows as playing from further back.
      if (!value.isPlaying || position >= completedAt) return;
      _completedAt = null;
    }
    final duration = value.duration;
    final pastEnd = duration > Duration.zero &&
        position.inMilliseconds / duration.inMilliseconds >=
            _kFinishedThreshold;
    final finishedRecorded = _finishedEmitted || request.markFinished == null;
    if (pastEnd && finishedRecorded) {
      _lastKnownPosition = null;
    } else if (position > Duration.zero || _lastKnownPosition != null) {
      _lastKnownPosition = position;
    }
  }

  /// The controller's position, or the native sample for media of unknown
  /// duration: the plugin clamps positions to its duration, including zero.
  Duration _playbackPosition(VideoPlayerController controller) {
    final backend = platform.VideoPlayerPlatform.instance;
    return controller.value.duration <= Duration.zero &&
            backend is SharedVideoEvents
        ? backend.latestPosition(_nativePlayerId) ?? controller.value.position
        : controller.value.position;
  }

  /// Releases the failed player (leaving fullscreen first) and shows why.
  Future<void> _failPlayback(_PlaybackAttempt attempt) async {
    final request = attempt.request;
    final message = sourceErrorMessage(request.title, request.kind);
    await _stopFailedSession(attempt.lease, message);
    _showMessage(message, attempt.generation);
  }

  /// Stops the session this screen owns because playback failed. While it
  /// stops, the screen already shows [message] rather than "stopped".
  Future<void> _stopFailedSession(
    PlaybackSessionLease lease,
    String message,
  ) async {
    _failureMessage = message;
    try {
      await lease.stop();
    } catch (_) {
      // The failure message matters more than a failed cleanup.
    } finally {
      _failureMessage = null;
    }
  }

  /// Closes Chewie's fullscreen route, if open, while its controller is
  /// still alive, so the route never outlives the controller it draws.
  ///
  /// Exactly that route is removed, wherever it is in the stack: when
  /// another player screen opened on top of it and took over, that screen
  /// must stay. (Chewie's own exit pops the top route, whichever it is.)
  /// The error or "stopped" view and Retry live on this screen, underneath.
  /// Chewie restores orientation and system bars in a continuation that
  /// runs once the route is gone and still uses the controller, so that
  /// continuation gets a turn before the caller disposes the controller.
  Future<void> _leaveFullScreen() async {
    final route = _fullScreenRoute;
    _fullScreenRoute = null;
    if (route == null || !route.isActive) return;
    route.navigator?.removeRoute(route);
    await Future<void>.delayed(Duration.zero);
  }

  /// Releases whatever a failed [_startPlayback] left behind, so the error
  /// ([message]) can be shown afterwards.
  Future<void> _cleanUpFailedStart(
    _PlaybackAttempt attempt,
    VideoPlayerController? controller,
    String message,
  ) async {
    // The plugin exposes no production creation-status API. Its player ID
    // distinguishes failed creation from errors after a native player exists.
    // ignore: invalid_use_of_visible_for_testing_member
    final creationFailed = controller?.playerId == -1;
    if (creationFailed && controller != null) {
      // Failed creation leaves the plugin's creation completer unresolved.
      // No native resource exists, so dispose must not block source cleanup.
      if (identical(_videoController, controller)) _videoController = null;
      unawaited(_disposeController(controller).catchError((_) {}));
    }
    if (attempt.lease.isCurrent) {
      await _stopFailedSession(attempt.lease, message);
    } else if (controller != null && !creationFailed) {
      try {
        await _disposeController(controller);
      } catch (_) {
        // Surface the original failure after cleanup is attempted.
      }
    }
  }

  /// Builds the request, looking up the playback URL when the route supplied
  /// only a media ID (no typed request and no URL in the route extra).
  Future<PlaybackRequest> _resolveRequest() async {
    var request = _effectiveRequest();
    if (widget.request == null && widget.mediaUrl == null) {
      request = await resolveServerPlaybackSource(
          request, ref.read(apiClientProvider));
    }
    return resolveNativeVideoSource(request);
  }

  Future<void> _playController(
    VideoPlayerController controller,
    PlaybackSessionLease lease,
    int nativePlayerId,
  ) async {
    if (!lease.isCurrent) return;
    if (controller.value.duration <= Duration.zero) {
      final backend = platform.VideoPlayerPlatform.instance;
      final position = backend is SharedVideoEvents
          ? backend.latestPosition(nativePlayerId) ?? controller.value.position
          : controller.value.position;
      // play() treats position == duration as end-of-file. Zero duration is
      // unknown, so preserve the native elapsed position before resuming.
      controller.value =
          controller.value.copyWith(position: position, isCompleted: false);
    }
    final startPaused = _startPaused;
    _startPaused = false;
    if (!startPaused) await controller.play();
  }

  PlaybackRequest _effectiveRequest() {
    final next = _sequenceMedia;
    if (next != null) {
      final client = ref.read(apiClientProvider);
      final progress = ref.read(progressQueueProvider);
      return ServerPlaybackRequest(
          mediaId: next.id,
          serverOrigin: ref.read(playerBaseUrlProvider).origin,
          userId: widget.serverUserId,
          sourceUri: Uri.parse(client.playbackUrl(next)),
          title: next.displayTitle,
          startPosition: 0,
          savePosition: (seconds) => progress.enqueue(next.id, seconds),
          markFinished: () => progress.enqueueFinished(next.id));
    }
    final request = widget.request;
    if (request != null) return request;
    final title = widget.mediaTitle ??
        (widget.isPublicShare ? 'Shared Video' : 'Video – ${widget.mediaId}');
    if (widget.isPublicShare) {
      final url = widget.mediaUrl;
      if (url == null) throw StateError('Public video share has no stream URL');
      return PublicSharePlaybackRequest(
        shareToken: shareTokenFromUrl(Uri.parse(url)),
        sourceUri: Uri.parse(url),
        title: title,
      );
    }

    final client = ref.read(apiClientProvider);
    final mediaId = int.tryParse(widget.mediaId) ?? 0;
    final url = widget.mediaUrl ?? client.streamUrl(mediaId);
    final queue = ref.read(progressQueueProvider);
    return ServerPlaybackRequest(
      mediaId: mediaId,
      serverOrigin: ref.read(playerBaseUrlProvider).origin,
      userId: widget.serverUserId,
      sourceUri: Uri.parse(url),
      title: title,
      startPosition: widget.startPosition,
      readPosition: widget.startPosition == null
          ? () => client.getMediaProgress(mediaId)
          : null,
      savePosition: (seconds) => queue.enqueue(mediaId, seconds),
      markFinished: () => queue.enqueueFinished(mediaId),
    );
  }

  // ---------------------------------------------------------------------------
  // Progress reporting
  // ---------------------------------------------------------------------------

  /// Starts a periodic timer that emits progress updates every
  /// [_kProgressInterval] and marks the item finished at [_kFinishedThreshold].
  ///
  /// The request captures server queue or local repository callbacks, keeping
  /// progress bound to the source without reading providers after disposal.
  void _startProgressTicker(
    PlaybackRequest request,
    PlaybackSessionLease lease,
  ) {
    _finishedEmitted = false;
    _finishedPending = false;
    _progressTimer?.cancel();
    _videoController?.addListener(_onVideoValueChanged);
    _progressTimer = Timer.periodic(_kProgressInterval, (_) {
      unawaited(_recordProgress(request, lease: lease));
    });
  }

  void _onVideoValueChanged() {
    final controller = _videoController;
    final request = _activeRequest;
    final lease = _sessionLease;
    if (controller == null || request == null || lease == null) return;
    if (!controller.value.isPlaying && lease.isCurrent) {
      unawaited(_recordProgress(request, lease: lease, force: true));
    }
  }

  Future<void> _recordProgress(
    PlaybackRequest request, {
    PlaybackSessionLease? lease,
    bool force = false,
    bool allowStaleLease = false,
  }) {
    final controller = _videoController;
    final savePosition = request.savePosition;
    final markFinished = request.markFinished;
    if (controller == null || savePosition == null || markFinished == null) {
      return _progressWrite;
    }
    if (!controller.value.isInitialized) return _progressWrite;
    if (_finishedEmitted || (_finishedPending && !force)) return _progressWrite;
    if (!force && !controller.value.isPlaying) return _progressWrite;
    if (!allowStaleLease && (lease == null || !lease.isCurrent)) {
      return _progressWrite;
    }

    final duration = controller.value.duration;
    final position = _playbackPosition(controller);
    final reachedFinish = _nativeCompleted ||
        (duration.inMilliseconds > 0 &&
            position.inMilliseconds / duration.inMilliseconds >=
                _kFinishedThreshold);
    if (reachedFinish) _finishedPending = true;
    _progressWrite = _progressWrite.then((_) async {
      if (_finishedEmitted) return;
      try {
        await savePosition(position.inMilliseconds / 1000.0);
      } catch (_) {}
      if (!reachedFinish) return;
      try {
        await markFinished();
        if (lease?.isCurrent == true || allowStaleLease) {
          _finishedEmitted = true;
          // Recorded: a later Retry replays by the usual rules.
          _lastKnownPosition = null;
        }
      } catch (_) {
        // The next tick or final save retries failed local/database writes.
      } finally {
        _finishedPending = false;
      }
    });
    return _progressWrite;
  }

  Future<void>? _ownedStop;
  bool _disposing = false;
  final _controllerDisposals =
      Expando<Future<void>>('video controller disposal');

  Future<void> _disposeController(VideoPlayerController controller) =>
      _controllerDisposals[controller] ??= controller.dispose();

  Future<void> _stopOwnedSession() {
    final pending = _ownedStop;
    if (pending != null) return pending;
    final stopping = _performOwnedStop();
    _ownedStop = stopping;
    return stopping.whenComplete(() {
      if (identical(_ownedStop, stopping)) _ownedStop = null;
    });
  }

  Future<void> _performOwnedStop() async {
    // Another item may have taken the player while this one was preparing.
    playbackWait.cancel();
    if (mounted && !_disposing) {
      if (!_restarting) {
        setState(() {
          _isLoading = false;
          _error = _failureMessage ?? kPlaybackStoppedMessage;
        });
      }
      await _leaveFullScreen();
    }
    await _completionSubscription?.cancel();
    _completionSubscription = null;
    final hadProgress = _progressTimer != null;
    _progressTimer?.cancel();
    _progressTimer = null;
    final request = _activeRequest;
    final controller = _videoController;
    final lease = _sessionLease;
    if (request != null && controller != null) {
      try {
        await controller.pause();
      } catch (_) {}
      if (hadProgress) {
        await _recordProgress(
          request,
          lease: lease,
          force: true,
          allowStaleLease: true,
        );
      }
    }
    controller?.removeListener(_onVideoValueChanged);
    _chewieController?.dispose();
    _chewieController = null;
    _videoController = null;
    _sessionLease = null;
    if (controller != null) await _disposeController(controller);
  }

  // ---------------------------------------------------------------------------
  // Casting
  // ---------------------------------------------------------------------------

  @override
  PlaybackRequest? get castableRequest => _activeRequest;

  @override
  bool get castIsVideo => true;

  @override
  Duration currentLocalPosition() =>
      _videoController?.value.position ?? _lastKnownPosition ?? Duration.zero;

  @override
  Future<void> pauseLocalPlayback() async {
    await _leaveFullScreen();
    await _videoController?.pause();
  }

  @override
  void onCastEnded(Duration? position) {
    // Finished on the TV: start over here rather than at the very end.
    _lastKnownPosition = position ?? Duration.zero;
    _startPaused = true;
    _onRetry();
  }

  // ---------------------------------------------------------------------------
  // Error mapping
  // ---------------------------------------------------------------------------

  /// Shows the error view for [error], unless the attempt of [generation]
  /// was superseded or the screen is gone.
  ///
  /// The user gets the item's title and a plain reason from
  /// [playbackErrorMessage]. The debug log gets only the source kind and the
  /// error's type: the request identity carries share tokens and account
  /// IDs, and exception texts can carry URLs, none of which belong in logcat.
  void _showError(Object error, PlaybackRequest request, int generation) {
    _showMessage(_failureText(error, request), generation);
  }

  /// Logs the failure (kind and type only, see [_showError]) and returns the
  /// sentence for the user.
  String _failureText(Object error, PlaybackRequest request) {
    if (kDebugMode) {
      debugPrint(
        'Video playback (${request.kind.name}) failed: ${error.runtimeType}',
      );
    }
    return playbackErrorMessage(
      error,
      title: request.title,
      source: request.kind,
    );
  }

  /// Ends the loading state with [message] and the Retry button.
  void _showMessage(String message, int generation) {
    if (!mounted || _initGeneration != generation) return;
    setState(() {
      _error = message;
      _isLoading = false;
    });
  }

  final _personalBinding = PlaybackPersonalBinding();

  // ---------------------------------------------------------------------------
  // Build
  // ---------------------------------------------------------------------------

  @override
  Widget build(BuildContext context) {
    final casting = isCastingRequest;
    return Scaffold(
      backgroundColor: Colors.black,
      appBar: AppBar(
        actions: [
          buildCastButton(
            ready: !_isLoading && _error == null && _videoController != null,
          ),
          OverflowMenuButton(items: (_) => _menuItems(casting)),
        ],
        backgroundColor: Colors.black,
        foregroundColor: Colors.white,
        title: Text(_activeRequest?.title ??
            widget.mediaTitle ??
            (widget.isPublicShare
                ? 'Shared Video'
                : 'Video – ${widget.mediaId}')),
      ),
      body: casting ? const CastPlaybackView() : _buildBody(),
    );
  }

  /// Secondary actions; the video keeps the screen to itself.
  List<Widget> _menuItems(bool casting) {
    final request = _activeRequest;
    final personal = request != null &&
        !_isLoading &&
        _error == null &&
        !casting &&
        !widget.isPublicShare;
    final store = personal ? _personalBinding.storeFor(ref, request) : null;
    return [
      if (!widget.isPublicShare &&
          widget.request == null &&
          (_videos.length > 1 || widget.traverseFolders) &&
          !_isLoading &&
          _error == null &&
          !casting)
        OverflowMenuItem(
            key: const Key('video_sequence_shuffle'),
            icon: Icons.shuffle,
            label: 'Shuffle: ${_shuffle ? 'On' : 'Off'}',
            onSelected: _toggleShuffle),
      if (casting)
        OverflowMenuItem(
            key: const Key('cast_stop'),
            icon: Icons.stop,
            label: 'Return to this device',
            onSelected: stopCasting),
      if (request is ServerPlaybackRequest && !widget.isPublicShare && !casting)
        OverflowMenuItem(
            key: const Key('playback_details_button'),
            icon: Icons.description_outlined,
            label: 'Details',
            onSelected: () => openPlaybackDetails(context, request.mediaId)),
      if (store != null) ..._personalMenuItems(store),
    ];
  }

  List<Widget> _personalMenuItems(PersonalMediaStore store) {
    final request = _activeRequest!;
    final lease = _sessionLease;
    final controller = _videoController;
    void check() {
      if (!mounted ||
          lease == null ||
          !lease.isCurrent ||
          _sessionLease != lease ||
          _activeRequest?.identity != request.identity ||
          controller == null ||
          _videoController != controller ||
          _error != null) {
        throw StateError('Playback is no longer active.');
      }
    }

    return personalMediaMenuItems(context, store: store, title: request.title,
        position: () {
      check();
      return controller!.value.position;
    }, duration: () {
      check();
      return controller!.value.duration;
    }, onSeek: (position) async {
      check();
      await controller!.seekTo(position);
    });
  }

  /// Selects the appropriate body widget based on current state.
  Widget _buildBody() {
    if (_isLoading) return _buildLoadingView();
    if (_error != null) return _buildErrorView(_error!);
    if (_videoController == null || _chewieController == null) {
      return _buildLoadingView();
    }
    return _buildPlayerView();
  }

  /// Full-screen loading spinner shown while the player initialises, with a
  /// "preparing" label while the server is still producing the stream.
  Widget _buildLoadingView() {
    return PlaybackLoadingView(
      key: const Key('video_player_loading'),
      preparing: isPreparingPlayback,
    );
  }

  /// What Chewie draws in place of its controls for a failed player. Only
  /// a safety net: normally the error view below replaces the player.
  Widget _buildPlayerErrorNotice(PlaybackRequest request) {
    return Center(
      child: Padding(
        padding: const EdgeInsets.all(24),
        child: Text(
          sourceErrorMessage(request.title, request.kind),
          key: const Key('video_player_playback_error_message'),
          style: const TextStyle(color: Colors.white70),
          textAlign: TextAlign.center,
        ),
      ),
    );
  }

  /// Error view shown when initialisation or playback fails, and when
  /// another item took over the player.
  ///
  /// Provides a human-readable message and a retry button so the user can
  /// attempt re-initialisation without navigating away.
  Widget _buildErrorView(String message) {
    return Center(
      key: const Key('video_player_error'),
      child: Padding(
        padding: const EdgeInsets.all(24),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            const Icon(Icons.error_outline, color: Colors.white70, size: 64),
            const SizedBox(height: 16),
            Text(
              message,
              style: const TextStyle(color: Colors.white70),
              textAlign: TextAlign.center,
              key: const Key('video_player_error_message'),
            ),
            const SizedBox(height: 24),
            ElevatedButton(
              key: const Key('video_player_retry'),
              onPressed: _onRetry,
              child: const Text('Retry'),
            ),
          ],
        ),
      ),
    );
  }

  /// The Chewie player widget that fills the available space.
  Widget _buildPlayerView() {
    return Center(
      key: const Key('video_player_chewie'),
      child: AspectRatio(
        aspectRatio: _videoController!.value.aspectRatio,
        child: GestureDetector(
          key: const Key('video_player_double_tap'),
          behavior: HitTestBehavior.opaque,
          onDoubleTap: _toggleFullScreenFromGesture,
          child: Chewie(controller: _chewieController!),
        ),
      ),
    );
  }

  void _toggleFullScreenFromGesture() {
    final chewie = _chewieController;
    if (chewie == null) return;
    chewie.toggleFullScreen();
  }

  // ---------------------------------------------------------------------------
  // Actions
  // ---------------------------------------------------------------------------

  /// Tears down current controllers and re-runs [_initPlayer].
  ///
  /// Extracted to keep [_buildErrorView] below 30 lines (style guideline).
  void _onRetry() {
    unawaited(_retry());
  }

  /// Starts over. The spinner shows from the tap until the player or an
  /// error appears — also while the media lookup of an ID-only route runs.
  ///
  /// A tap while the screen is already loading is ignored, so two quick taps
  /// are one retry and one lookup. The loading state itself is the guard, on
  /// purpose: it ends whenever an error or the "stopped" view is published,
  /// so Retry always works again then. A flag held until [_initPlayer]
  /// returns would not, because that future never completes when the
  /// session is stopped while the native player initializes (the plugin
  /// drops the pending initialization of a disposed controller). Such an
  /// abandoned attempt is harmless: it holds no lease and touches no state.
  Future<void> _retry() async {
    if (_isLoading) return;
    _initGeneration++;
    setState(() {
      cancelPlaybackPreparation();
      _error = null;
      _isLoading = true;
      _finishedEmitted = false;
      _finishedPending = false;
    });
    _restarting = true;
    try {
      await _stopOwnedSession();
    } finally {
      _restarting = false;
    }
    await _sessionLease?.release();
    _sessionLease = null;
    if (!mounted) return;
    unawaited(_initPlayer());
  }
}

/// One run of [_VideoPlayerScreenState._initPlayer]: what is being played,
/// the ownership of the shared player it claimed, and the screen generation
/// that started it. A newer generation (Retry, another item) supersedes it.
class _PlaybackAttempt {
  const _PlaybackAttempt(this.request, this.lease, this.generation);

  final PlaybackRequest request;
  final PlaybackSessionLease lease;
  final int generation;
}

/// Unknown-duration media cannot provide a seek fraction. Keep playback,
/// muting and fullscreen available without dividing by a zero duration.
class _UnknownDurationControls extends StatelessWidget {
  const _UnknownDurationControls({
    required this.controller,
    required this.onPlay,
    required this.errorNotice,
  });

  final VideoPlayerController controller;
  final Future<void> Function() onPlay;

  /// Shown instead of the controls once the player failed. These controls
  /// replace Chewie's, which would otherwise show its error builder.
  final Widget Function() errorNotice;

  @override
  Widget build(BuildContext context) => AnimatedBuilder(
        animation: controller,
        builder: (context, _) =>
            controller.value.hasError ? errorNotice() : _buildBar(context),
      );

  Widget _buildBar(BuildContext context) => Align(
        alignment: Alignment.bottomCenter,
        child: ColoredBox(
          color: Colors.black54,
          child: Row(
            key: const Key('video_unknown_duration_controls'),
            mainAxisAlignment: MainAxisAlignment.spaceEvenly,
            children: [
              IconButton(
                tooltip: controller.value.isPlaying ? 'Pause' : 'Play',
                color: Colors.white,
                icon: Icon(controller.value.isPlaying
                    ? Icons.pause
                    : Icons.play_arrow),
                onPressed: () =>
                    controller.value.isPlaying ? controller.pause() : onPlay(),
              ),
              IconButton(
                tooltip: controller.value.volume == 0 ? 'Unmute' : 'Mute',
                color: Colors.white,
                icon: Icon(controller.value.volume == 0
                    ? Icons.volume_off
                    : Icons.volume_up),
                onPressed: () =>
                    controller.setVolume(controller.value.volume == 0 ? 1 : 0),
              ),
              IconButton(
                tooltip: 'Toggle fullscreen',
                color: Colors.white,
                icon: const Icon(Icons.fullscreen),
                onPressed: () =>
                    ChewieController.of(context).toggleFullScreen(),
              ),
            ],
          ),
        ),
      );
}
