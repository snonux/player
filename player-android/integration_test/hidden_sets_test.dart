import 'package:integration_test/integration_test.dart';

import '../test/screens/sets_list_screen_test.dart' as sets;

// Runs the library widget tests, including hide and unhide, on a device
// or emulator so Android's own rendering and menus handle the cards.
void main() {
  IntegrationTestWidgetsFlutterBinding.ensureInitialized();
  sets.hiddenSetChecks();
}
