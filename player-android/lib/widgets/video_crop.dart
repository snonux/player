import 'dart:async';

import 'package:chewie/chewie.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:video_player/video_player.dart';

/// Crop to screen for fullscreen video, the counterpart of the web player's
/// ✂️ button: the picture fills the display's aspect ratio and the parts that
/// spill over are trimmed, instead of showing black bars.
///
/// Chewie draws its own letterboxed video and offers no fit option, so the
/// crop is a second view of the same texture, scaled to cover and clipped,
/// passed as Chewie's `overlay`. Chewie stacks that overlay above its video
/// and below its controls, so the cropped picture hides the letterboxed one
/// while the controls keep working on top.
class VideoCropOverlay extends StatelessWidget {
  const VideoCropOverlay({
    super.key,
    required this.controller,
    required this.crop,
  });

  final VideoPlayerController controller;
  final ValueListenable<bool> crop;

  @override
  Widget build(BuildContext context) {
    return ValueListenableBuilder<bool>(
      valueListenable: crop,
      builder: (context, cropped, _) {
        // Only the fullscreen route crops; the inline player keeps the
        // whole picture even while the flag is still set.
        if (!cropped || !ChewieController.of(context).isFullScreen) {
          return const SizedBox.shrink();
        }
        return SizedBox.expand(
          key: const Key('video_crop_overlay'),
          child: ColoredBox(
            color: Colors.black,
            child: ClipRect(
              child: FittedBox(
                fit: BoxFit.cover,
                // Any box with the video's aspect ratio works: FittedBox
                // scales it until it covers the screen.
                child: SizedBox(
                  width: controller.value.aspectRatio,
                  height: 1,
                  child: VideoPlayer(controller),
                ),
              ),
            ),
          ),
        );
      },
    );
  }
}

/// Wraps Chewie's fullscreen page with a labelled crop toggle in the top
/// corner. Like Chewie's controls, the toggle stays out of the picture until
/// the screen is touched, then fades again after [visibleFor]. A
/// [Listener] reveals it so the touch still reaches Chewie (which shows its
/// own controls on the same tap). While hidden it ignores taps, so a stray
/// touch in the corner never changes the picture, but it stays in the
/// semantics tree for TalkBack.
class VideoCropFullscreenFrame extends StatefulWidget {
  const VideoCropFullscreenFrame({
    super.key,
    required this.crop,
    required this.child,
    this.visibleFor = const Duration(seconds: 3),
  });

  final ValueNotifier<bool> crop;
  final Widget child;
  final Duration visibleFor;

  @override
  State<VideoCropFullscreenFrame> createState() =>
      _VideoCropFullscreenFrameState();
}

class _VideoCropFullscreenFrameState extends State<VideoCropFullscreenFrame> {
  bool _visible = false;
  Timer? _hideTimer;

  void _reveal() {
    _hideTimer?.cancel();
    _hideTimer = Timer(widget.visibleFor, () {
      if (mounted) setState(() => _visible = false);
    });
    if (!_visible) setState(() => _visible = true);
  }

  @override
  void dispose() {
    _hideTimer?.cancel();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    return Listener(
      behavior: HitTestBehavior.translucent,
      onPointerDown: (_) => _reveal(),
      child: Stack(
        fit: StackFit.expand,
        children: [
          widget.child,
          SafeArea(
            child: Align(
              alignment: Alignment.topRight,
              child: Padding(
                padding: const EdgeInsets.all(8),
                child: IgnorePointer(
                  ignoring: !_visible,
                  child: AnimatedOpacity(
                    opacity: _visible ? 1 : 0,
                    duration: const Duration(milliseconds: 200),
                    child: _cropButton(),
                  ),
                ),
              ),
            ),
          ),
        ],
      ),
    );
  }

  Widget _cropButton() {
    return ValueListenableBuilder<bool>(
      valueListenable: widget.crop,
      builder: (context, cropped, _) => IconButton(
        key: const Key('video_crop_toggle'),
        isSelected: cropped,
        tooltip: cropped ? 'Show whole picture' : 'Crop to screen',
        color: Colors.white,
        style: IconButton.styleFrom(
          backgroundColor: Colors.black54,
          minimumSize: const Size(48, 48),
        ),
        icon: const Icon(Icons.crop_free),
        selectedIcon: const Icon(Icons.fit_screen),
        onPressed: () => widget.crop.value = !cropped,
      ),
    );
  }
}
