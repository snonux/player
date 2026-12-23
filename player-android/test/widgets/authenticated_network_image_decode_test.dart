import 'package:flutter/widgets.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:player_android/widgets/authenticated_network_image.dart';

void main() {
  test('decode width is twice the larger side in physical pixels', () {
    expect(
        memCacheWidthFor(const BoxConstraints(maxWidth: 120, maxHeight: 90),
            devicePixelRatio: 3),
        720);
    expect(
        memCacheWidthFor(const BoxConstraints(maxWidth: 100),
            height: 160, devicePixelRatio: 2),
        640);
  });

  test('an unbounded box decodes at full size', () {
    expect(memCacheWidthFor(const BoxConstraints(), devicePixelRatio: 2),
        isNull);
  });
}
