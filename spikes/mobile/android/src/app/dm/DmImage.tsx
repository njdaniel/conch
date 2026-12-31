// One file of a message (#3334): a picture is fetched when its row is drawn
// and shown small; any other file is named, and opens in the browser. The
// session has the pictures (pictures.ts), so nothing is kept here.
//
// The small copy is a data: address. React Native's Image draws those from
// memory: it neither fetches them nor puts them in its cache on disk.
import { useEffect } from 'react';
import { Image, Text, View } from 'react-native';
import type { Picture } from '../../logic/dm';
import { Button, styles } from '../ui/common';
import type { Conversation } from './session';
import { dmStyles } from './styles';

export function DmImage(props: { conversation: Conversation; file: number; picture: Picture | undefined }) {
  const { conversation, file, picture } = props;
  useEffect(() => conversation.showPicture(file), [conversation, file]);

  switch (picture?.status) {
    case 'shown': {
      const { uri, width, height } = picture.preview;
      return (
        <Image
          source={{ uri }}
          style={[dmStyles.picture, { aspectRatio: width / height }]}
          resizeMode="contain"
          fadeDuration={0}
          accessible
          accessibilityRole="image"
          accessibilityLabel={`Picture, ${picture.name}`}
        />
      );
    }
    case 'failed':
      return (
        <View>
          <Text style={dmStyles.failed}>The picture did not load.</Text>
          <Button
            label="Try again"
            hint="Loads the picture again"
            onPress={() => {
              conversation.retryPicture(file);
            }}
          />
        </View>
      );
    case 'file':
      return <Text style={dmStyles.fileLine}>{`Attached: ${picture.name}. Open Conch in the browser to get this file.`}</Text>;
    case 'unshown':
      return <Text style={dmStyles.fileLine}>{`Attached: ${picture.name}. This app cannot show this picture. Open Conch in the browser to get it.`}</Text>;
    case 'gone':
      return <Text style={dmStyles.fileLine}>An attached file is no longer available.</Text>;
    default:
      return <Text style={dmStyles.fileLine}>Loading the attached file…</Text>;
  }
}
